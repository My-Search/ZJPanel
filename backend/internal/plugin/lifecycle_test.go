package plugin

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/plugin/worker"
	"zjpanel/backend/plugins/notifywebhook"
	sdk "zjpanel/backend/sdk/plugin"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == worker.Command {
		if worker.Run() != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func pluginZip(t *testing.T, manifest, source string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, file := range []struct{ name, text string }{{"plugin.yaml", manifest}, {"main.go", source}} {
		f, err := w.Create(file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(file.text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 文档里的第一份插件就是可执行契约，不能用编译进测试程序的插件代替。
func TestExternalPluginFromGuide(t *testing.T) {
	guide, err := os.ReadFile("../../../docs/PLUGINS.md")
	if err != nil {
		t.Fatal(err)
	}
	block := func(lang string) string {
		_, rest, ok := strings.Cut(strings.ReplaceAll(string(guide), "\r\n", "\n"), "```"+lang+"\n")
		code, _, end := strings.Cut(rest, "\n```")
		if !ok || !end {
			t.Fatalf("开发文档缺少 %s 示例", lang)
		}
		return code
	}
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dist"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, language := range map[string]string{"main.go": "go", "plugin.yaml": "yaml", "dist/index.html": "html"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(block(language)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := buildArchive(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.InstallZip(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Enable(id); err == nil {
		t.Fatal("未授权包不应启动")
	}
	b, err := readBundle(m.extDir(id))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Approve(id, b.digest); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Enable(id); err != nil {
			t.Fatal(err)
		}
		page := httptest.NewRecorder()
		m.ServeAsset(page, httptest.NewRequest("GET", "/plugin-assets/"+id+"/", nil), id, "/")
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "ZJP.request('/hello") {
			t.Fatal("文档示例页面无法加载")
		}
		resp := httptest.NewRecorder()
		m.DispatchRoute(resp, httptest.NewRequest("GET", "/api/plugin/"+id+"/hello?name=world", nil), id, "/hello")
		if resp.Code != http.StatusOK || resp.Body.String() != "hello world" {
			t.Fatalf("HTTP 示例: %d %q", resp.Code, resp.Body.String())
		}
		tool := m.mcp.Get(id + "_hello")
		if tool == nil {
			t.Fatal("未注册 hello")
		}
		if got, err := tool.Handler(map[string]any{"name": "world"}); err != nil || got != "hello world" {
			t.Fatalf("调用 hello: %q, %v", got, err)
		}
		if err := m.Disable(id); err != nil {
			t.Fatal(err)
		}
		if m.mcp.Get(id+"_hello") != nil {
			t.Fatal("停用后工具残留")
		}
	}
	if err := m.Uninstall(id); err != nil {
		t.Fatal(err)
	}
}

func TestNotifyWebhookSubscriptionsFollowRuntime(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer ts.Close()
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := notifywebhook.New()
	m.RegisterBuiltin(func() sdk.Plugin { return p })
	id := p.Meta().ID
	if err := m.db.Create(&model.PluginSetting{PluginID: id, Key: "hook_url", Value: ts.URL}).Error; err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		action func(string) error
		want   int32
	}{{m.Enable, 1}, {m.Disable, 0}, {m.Enable, 1}} {
		if err := step.action(id); err != nil {
			t.Fatal(err)
		}
		calls.Store(0)
		m.bus.Publish("sitecheck.down", nil)
		if got := calls.Load(); got != step.want {
			t.Errorf("一次事件推送了 %d 次，预期 %d 次", got, step.want)
		}
	}
}

type lifecyclePlugin struct {
	init  func(sdk.Context) error
	stops int
}

func (*lifecyclePlugin) Meta() sdk.Meta {
	return sdk.Meta{ID: "fixture", Name: "Fixture", Version: "1.0.0"}
}
func (p *lifecyclePlugin) OnInit(c sdk.Context) error { return p.init(c) }
func (p *lifecyclePlugin) OnShutdown()                { p.stops++ }

func TestFailedInitRollsBackContributions(t *testing.T) {
	for _, mode := range []string{"error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			m, _ := newBadgeTestManager(t)
			defer m.StopAll()
			jobs, events := 0, 0
			m.addCron = func(string, func()) any { jobs++; return jobs }
			m.rmCron = func(any) { jobs-- }
			p := &lifecyclePlugin{init: func(c sdk.Context) error {
				c.RegisterCron("1 * * * *", func() {})
				c.SubscribeEvent("test", func(map[string]any) { events++ })
				c.RegisterMCPToolWithOptions("hello", "hello", nil, sdk.MCPToolOptions{Mutating: true}, func(map[string]any) (string, error) { return "", nil })
				c.RegisterDNSProvider("fixture", "test", nil, nil)
				c.RegisterDeployTarget("fixture", "test", nil, nil)
				if mode == "panic" {
					panic("test")
				}
				return errors.New("test")
			}}
			m.RegisterBuiltin(func() sdk.Plugin { return p })
			if err := m.Enable("fixture"); err == nil {
				t.Fatal("未报告初始化失败")
			}
			m.bus.Publish("test", nil)
			_, dnsErr := m.dns.Get("fixture")
			_, targetErr := m.tgt.Get("fixture")
			if jobs != 0 || events != 0 || m.mcp.Get("fixture_hello") != nil || dnsErr == nil || targetErr == nil || p.stops != 1 {
				t.Fatalf("回滚不完整: cron=%d events=%d tool=%t dns=%t target=%t shutdown=%d", jobs, events, m.mcp.Get("fixture_hello") != nil, dnsErr == nil, targetErr == nil, p.stops)
			}
		})
	}
}
