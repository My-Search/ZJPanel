package plugin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"zjpanel/backend/internal/model"
	sdk "zjpanel/backend/sdk/plugin"
)

func samplePackage(t *testing.T, version, perm, extra, init string) []byte {
	t.Helper()
	manifest := fmt.Sprintf("id: sample\nname: Sample\nversion: %s\npermissions: [%s]\n%s\n", version, perm, extra)
	source := `package main
import sdk "zjpanel/backend/sdk/plugin"
import "errors"
type P struct{}
func New()sdk.Plugin{return &P{}}
func(p *P)Meta()sdk.Meta{return sdk.Meta{ID:"sample",Version:"` + version + `"}}
func(p *P)OnShutdown(){}
func(p *P)OnInit(c sdk.Context)error{
    c.RegisterMCPToolWithOptions("version","version",nil,sdk.MCPToolOptions{Mutating:true},func(m map[string]any)(string,error){return "` + version + `",nil})
    if v,_:=c.SettingGet("name");v=="reject"{return errors.New("rejected")}
    ` + init + `
    return nil
}`
	return pluginZip(t, manifest, source)
}
func installApproved(t *testing.T, m *Manager, data []byte) Preview {
	t.Helper()
	info, err := Inspect(data)
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.InstallReviewed(data, "zip", info.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Approve(id, info.Digest); err != nil {
		t.Fatal(err)
	}
	return info
}
func checkVersion(t *testing.T, m *Manager, want string) {
	t.Helper()
	tool := m.mcp.Get("sample_version")
	if tool == nil {
		t.Fatal("plugin tool missing")
	}
	if got, err := tool.Handler(nil); err != nil || got != want {
		t.Fatalf("version: %s want %s: %v", got, want, err)
	}
}

const configYAML = "settings:\n  - {key: name, title: Name, type: text}\n  - {key: credential, title: Secret, type: password}"

func TestExternalApprovalAndIsolation(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	data := samplePackage(t, "1.0.0", "", "", "")
	if _, err := m.InstallReviewed(data, "zip", "invalid"); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	info := installApproved(t, m, data)
	if err := m.Enable(info.ID); err == nil || !strings.Contains(err.Error(), "mcp.register") {
		t.Fatalf("未声明 MCP 权限: %v", err)
	}
	if m.mcp.Get("sample_version") != nil {
		t.Fatal("未授权工具残留")
	}
	file := filepath.Join(m.extDir(info.ID), "plugin.yaml")
	if err := os.WriteFile(file, []byte("id: sample\nname: Sample\nversion: 1.0.0\npermissions: [mcp.register]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Enable(info.ID); err == nil {
		t.Fatal("变更内容后沿用了旧授权")
	}
	if err := m.Approve(info.ID, info.Digest); err == nil {
		t.Fatal("接受了过期审批")
	}
}

func TestSettingsStateAndUpgradeRollback(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	old := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	id := old.ID
	if err := m.SaveSettings(id, map[string]string{"name": "initial", "credential": "example"}); err != nil {
		t.Fatal(err)
	}
	if m.current(id) != nil {
		t.Fatal("设置不应启动已停用插件")
	}
	var secret model.PluginSetting
	if err := m.db.Where("plugin_id = ? AND key = ?", id, "credential").First(&secret).Error; err != nil || !strings.HasPrefix(secret.Value, "v2:") {
		t.Fatal("设置未加密", err)
	}
	if err := m.Enable(id); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveSettings(id, map[string]string{"name": "accepted", "credential": PasswordMask}); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveSettings(id, map[string]string{"name": "reject"}); err == nil {
		t.Fatal("重载失败必须上报")
	}
	checkVersion(t, m, "1.0.0")
	if got, err := m.current(id).ctx.SettingGet("name"); err != nil || got != "accepted" {
		t.Fatalf("配置未回滚: %q %v", got, err)
	}
	if got, err := m.current(id).ctx.SettingGet("credential"); err != nil || got != "example" {
		t.Fatal("掩码写入覆盖了原值", err)
	}
	bad := samplePackage(t, "1.1.0", "mcp.register", configYAML, `return errors.New("bad upgrade")`)
	info, err := Inspect(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Upgrade(id, bad, info.Digest, "zip"); err == nil || !strings.Contains(err.Error(), "bad upgrade") {
		t.Fatal("升级失败未上报", err)
	}
	checkVersion(t, m, "1.0.0")
	disk, err := readBundle(m.extDir(id))
	if err != nil || disk.digest != old.Digest {
		t.Fatal("旧包未恢复", err)
	}
	newData := samplePackage(t, "2.0.0", "mcp.register", "settings:\n  - {key: token, type: password}\nrenameSettings: {token: credential}", "")
	info, err = Inspect(newData)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Upgrade(id, newData, info.Digest, "zip"); err != nil {
		t.Fatal(err)
	}
	checkVersion(t, m, "2.0.0")
	if got, err := m.current(id).ctx.SettingGet("token"); err != nil || got != "example" {
		t.Fatal("升级未重封密码", err)
	}
	if err = m.Approve(id, ""); err != nil {
		t.Fatal(err)
	}
	if m.current(id) != nil || m.Enable(id) == nil {
		t.Fatal("撤销后仍然运行或可以重启")
	}
}

func TestCLIAndSignedDistribution(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	for _, args := range [][]string{{"create", "sample"}, {"validate", "sample"}, {"test", "sample"}, {"keygen", "signing.key"}, {"build", "sample", "sample.zip", "signing.key"}, {"catalog", "signing.key", "index.json", "sample.zip"}} {
		if err := RunCLI(ctx, args); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
	}
	key, err := signingKey("signing.key")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(catalogKey, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	catalog, err := os.ReadFile("index.json")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseCatalog(catalog)
	if err != nil || len(entries) != 1 || entries[0].ID != "sample" {
		t.Fatal("目录校验", err)
	}
	data, err := os.ReadFile("sample.zip")
	if err != nil {
		t.Fatal(err)
	}
	env, err := openDev(data)
	if err != nil {
		t.Fatal(err)
	}
	defer env.close()
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/plugin/sample/hello", nil)
	env.manager.DispatchRoute(resp, req, "sample", "/hello")
	if resp.Code != 200 || resp.Body.String() != "sample" {
		t.Fatalf("HTTP: %d %s", resp.Code, resp.Body.String())
	}
	page := httptest.NewRecorder()
	env.manager.ServeAsset(page, req, "sample", "/")
	if !strings.Contains(page.Header().Get("Content-Security-Policy"), "sandbox allow-scripts") || !strings.Contains(page.Body.String(), "window.ZJP") {
		t.Fatal("外部页没有隔离或未提供 SDK")
	}
	checkOfflineCatalog(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(catalogKey, base64.StdEncoding.EncodeToString(pub))
	if _, err = parseCatalog(catalog); err == nil {
		t.Fatal("错误的目录信任根")
	}
	if _, err = Inspect(data); err == nil {
		t.Fatal("错误的包信任根")
	}
}

func TestConcurrentEnableAndOldInstance(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	m.RegisterBuiltin(func() sdk.Plugin { return &lifecyclePlugin{init: func(c sdk.Context) error { return nil }} })
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- m.Enable("fixture") }()
	}
	wg.Wait()
	close(errs)
	n := 0
	for e := range errs {
		if e == nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("启动次数 %d", n)
	}
	old := m.current("fixture")
	if err := m.Disable("fixture"); err != nil {
		t.Fatal(err)
	}
	if err := m.Enable("fixture"); err != nil {
		t.Fatal(err)
	}
	old.ctx.SetMenuBadge(8)
	if m.current("fixture").badge != 0 {
		t.Fatal("旧实例污染角标")
	}
	if err := old.ctx.SettingSet("test", "late"); err == nil {
		t.Fatal("旧实例写入了配置")
	}
}
