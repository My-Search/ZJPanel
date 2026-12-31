package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
	sdk "zjpanel/backend/sdk/plugin"
)

func TestInitBadgeAndMountRollback(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	jobs, events := 0, 0
	m.addCron = func(string, func()) any { jobs++; return jobs }
	m.rmCron = func(any) { jobs-- }
	conflict := true
	m.RegisterBuiltin(func() sdk.Plugin {
		return &lifecyclePlugin{init: func(c sdk.Context) error {
			c.SetMenuBadge(7)
			c.RegisterCron("* * * * *", func() {})
			c.SubscribeEvent("fixture.test", func(map[string]any) { events++ })
			c.RegisterDNSProvider("fixture", "DNS", nil, nil)
			c.RegisterDeployTarget("fixture", "Deploy", nil, nil)
			c.RegisterMCPToolWithOptions("test", "Test", nil, sdk.MCPToolOptions{Mutating: true}, nil)
			if conflict {
				c.RegisterMCPToolWithOptions("test", "Duplicate", nil, sdk.MCPToolOptions{Mutating: true}, nil)
			}
			return nil
		}}
	})
	if err := m.Enable("fixture"); err == nil {
		t.Fatal("未拒绝重名工具")
	}
	m.bus.Publish("fixture.test", nil)
	_, dnsErr := m.dns.Get("fixture")
	_, deployErr := m.tgt.Get("fixture")
	if jobs != 0 || events != 0 || m.mcp.Get("fixture_test") != nil || dnsErr == nil || deployErr == nil {
		t.Fatal("部分挂载失败后仍有注册项")
	}
	conflict = false
	if err := m.Enable("fixture"); err != nil {
		t.Fatal(err)
	}
	m.bus.Publish("fixture.test", nil)
	if m.current("fixture").badge != 7 || jobs != 1 || events != 1 {
		t.Fatal("初始化角标或注册数量不符")
	}
}

func TestUpgradeRejectsDependencyCycleBeforeStopping(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	info := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", "", ""))
	if err := m.Enable(info.ID); err != nil {
		t.Fatal(err)
	}
	peer := pluginZip(t, "id: peer\nname: Peer\nversion: 1.0.0\ndependencies: {sample: '>=1.0.0'}\n", `package main
import sdk "zjpanel/backend/sdk/plugin"
type P struct{}
func New() sdk.Plugin { return &P{} }
func (p *P) Meta() sdk.Meta { return sdk.Meta{ID:"peer",Version:"1.0.0"} }
func (p *P) OnInit(c sdk.Context) error { return nil }
func (p *P) OnShutdown() {}`)
	installApproved(t, m, peer)
	if err := m.Enable("peer"); err != nil {
		t.Fatal(err)
	}
	before := m.current(info.ID)
	data := samplePackage(t, "2.0.0", "mcp.register", "dependencies: {peer: '*'}", "")
	preview, err := Inspect(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Upgrade(info.ID, data, preview.Digest, "zip"); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("循环依赖: %v", err)
	}
	if m.current(info.ID) != before {
		t.Fatal("检查依赖失败不应重启旧实例")
	}
	checkVersion(t, m, "1.0.0")
}

func checkOfflineCatalog(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	index, err := filepath.Abs("index.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(catalogURL, index)
	entries, err := Catalog(ctx)
	if err != nil || len(entries) != 1 {
		t.Fatal("目录不可用", err)
	}
	item := entries[0]
	data, err := DownloadCatalog(ctx, item.ID, item.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	installApproved(t, m, data)
	m.CheckUpdates(entries)
	if !entries[0].Current {
		t.Fatal("已安装相同版本仍提示升级")
	}
	if err = os.WriteFile(item.File, data[:len(data)-1], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = DownloadCatalog(ctx, item.ID, item.SHA256); err == nil {
		t.Fatal("接受了内容变化的 ZIP")
	}
}

func TestExternalUIBoundToRuntime(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := scaffold("sample"); err != nil {
		t.Fatal(err)
	}
	data, err := buildArchive("sample", nil)
	if err != nil {
		t.Fatal(err)
	}
	env, err := openDev(data)
	if err != nil {
		t.Fatal(err)
	}
	defer env.close()
	m := env.manager
	entry := m.MenuItems("")[0]
	instance, _ := entry["instance"].(string)
	if instance == "" {
		t.Fatal("缺少运行实例标识")
	}
	req := httptest.NewRequest("GET", "/api/plugin/sample/hello", nil)
	req.Header.Set("X-ZJPanel-Plugin-Instance", instance)
	call := func() int {
		w := httptest.NewRecorder()
		m.DispatchRoute(w, req, "sample", "/hello")
		return w.Code
	}
	if call() != http.StatusOK {
		t.Fatal("无法访问当前实例")
	}
	if err = m.Disable("sample"); err != nil {
		t.Fatal(err)
	}
	if err = m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	if call() != http.StatusConflict {
		t.Fatal("旧页面可以调用新的实例")
	}
	w := httptest.NewRecorder()
	m.ServeAsset(w, httptest.NewRequest("GET", "/plugin-assets/sample/?_instance="+instance, nil), "sample", "/")
	if w.Code != http.StatusConflict {
		t.Fatal("旧菜单为新页面提供了过期的权限")
	}
}

func TestMigrationDoesNotReplayAfterRestart(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	if err := m.SaveSettings("sample", map[string]string{"name": "old"}); err != nil {
		t.Fatal(err)
	}
	data := samplePackage(t, "1.1.0", "mcp.register", "settings:\n  - {key: title, type: text}\nrenameSettings: {title: name}", "")
	info, err := Inspect(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Upgrade("sample", data, info.Digest, "zip"); err != nil {
		t.Fatal(err)
	}
	if m.current("sample") != nil {
		t.Fatal("升级启动了停用的插件")
	}
	var count int64
	if err = m.db.Model(&model.PluginSetting{}).Where("plugin_id = ? AND key = ?", "sample", "name").Count(&count).Error; err != nil || count != 0 {
		t.Fatal("旧键未移除", err)
	}
	if err = m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	if v, err := m.current("sample").ctx.SettingGet("title"); err != nil || v != "old" {
		t.Fatal("新键未生效", err)
	}
	if err = m.SaveSettings("sample", map[string]string{"title": "new"}); err != nil {
		t.Fatal(err)
	}
	if v, err := m.current("sample").ctx.SettingGet("title"); err != nil || v != "new" {
		t.Fatal("重载重复迁移", err)
	}
}
