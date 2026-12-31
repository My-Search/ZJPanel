package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	sdk "zjpanel/backend/sdk/plugin"
)

// TestBrowserIntegration 真实拉起本机 Chrome/Edge 走完整 MCP 动作链。
// 默认跳过（CI 无浏览器），本地显式开启：
//
//	ZJ_TEST_BROWSER=1 go test ./plugins/browser -run Integration -v
func TestBrowserIntegration(t *testing.T) {
	if os.Getenv("ZJ_TEST_BROWSER") == "" {
		t.Skip("设置 ZJ_TEST_BROWSER=1 才运行真实浏览器集成测试")
	}
	page := `<!doctype html><html><head><meta charset="utf-8"><title>浏览器测试</title></head>
<body><h1 id="h">Hello Agent浏览器</h1>
<input id="q" placeholder="输入">
<button id="b" onclick="document.getElementById('out').textContent='clicked:'+document.getElementById('q').value">提交</button>
<a id="pop" href="/?popup=1" target="_blank">新窗口</a>
<div id="out"></div></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}))
	defer srv.Close()

	svc := NewService(&fakeCtx{dir: t.TempDir()})
	svc.Configure()
	if err := svc.EnsureStarted(); err != nil {
		t.Fatalf("启动浏览器失败: %v", err)
	}
	defer svc.Shutdown()

	tab, err := svc.OpenTab(srv.URL)
	if err != nil {
		t.Fatalf("打开标签页失败: %v", err)
	}
	if tab.ID == "" {
		t.Fatal("标签页 ID 为空")
	}

	first := mustSnapshot(t, svc, tab.ID)
	if !strings.Contains(first.Text, "Hello Agent浏览器") {
		t.Fatalf("页面文本未包含标题: %q", first.Text)
	}
	inputRef, buttonRef, popRef := "", "", ""
	for _, el := range first.Elements {
		if el.Tag == "input" {
			inputRef = el.Ref
		}
		if el.Tag == "button" {
			buttonRef = el.Ref
		}
		if el.Tag == "a" && strings.Contains(el.Href, "popup=1") {
			popRef = el.Ref
		}
	}
	if inputRef == "" || buttonRef == "" {
		t.Fatalf("快照未找到输入框/按钮: %+v", first.Elements)
	}

	if _, err := svc.Do("type", map[string]any{"tabId": tab.ID, "ref": inputRef, "text": "运维测试"}); err != nil {
		t.Fatalf("输入失败: %v", err)
	}
	if _, err := svc.Do("click", map[string]any{"tabId": tab.ID, "ref": buttonRef}); err != nil {
		t.Fatalf("点击失败: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out, err := svc.Do("eval", map[string]any{"tabId": tab.ID, "expression": "document.getElementById('out').textContent"})
		if err == nil && strings.Contains(fmt.Sprint(out), "clicked:运维测试") {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	res, err := svc.Do("eval", map[string]any{"tabId": tab.ID, "expression": "document.getElementById('out').textContent"})
	if err != nil {
		t.Fatalf("执行 JS 失败: %v", err)
	}
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), "clicked:运维测试") {
		t.Fatalf("点击结果不符合预期: %s", raw)
	}

	// target=_blank 新开的标签页应被 tabs 动作领养，Agent 才能继续操作。
	if popRef != "" {
		if _, err := svc.Do("click", map[string]any{"tabId": tab.ID, "ref": popRef}); err != nil {
			t.Fatalf("点击新窗口链接失败: %v", err)
		}
		time.Sleep(600 * time.Millisecond)
		out, err := svc.Do("tabs", nil)
		if err != nil {
			t.Fatalf("列出标签页失败: %v", err)
		}
		m, _ := out.(map[string]any)
		tabs, _ := m["tabs"].([]TabView)
		if len(tabs) < 2 {
			t.Fatalf("未领养 target=_blank 新标签页: %+v", tabs)
		}
		for _, tv := range tabs {
			if tv.ID != tab.ID {
				_ = svc.CloseTab(tv.ID)
			}
		}
	}

	shot, err := svc.Do("screenshot", map[string]any{"tabId": tab.ID})
	if err != nil {
		t.Fatalf("截图失败: %v", err)
	}
	shotRaw, _ := json.Marshal(shot)
	if !strings.Contains(string(shotRaw), `"path"`) {
		t.Fatalf("截图未返回路径: %s", shotRaw)
	}
	fullShot, err := svc.Do("screenshot", map[string]any{"tabId": tab.ID, "fullPage": true})
	if err != nil {
		t.Fatalf("整页截图失败: %v", err)
	}
	if m, ok := fullShot.(map[string]any); !ok || m["bytes"].(int) <= 0 {
		t.Fatalf("整页截图结果异常: %+v", fullShot)
	}
	if _, err := svc.Preview(tab.ID); err != nil {
		t.Fatalf("页面预览失败: %v", err)
	}
	if _, err := svc.Do("logs", map[string]any{"tabId": tab.ID}); err != nil {
		t.Fatalf("读取日志失败: %v", err)
	}
	if err := svc.CloseTab(tab.ID); err != nil {
		t.Fatalf("关闭标签页失败: %v", err)
	}
}

func mustSnapshot(t *testing.T, svc *Service, tabID string) snapResult {
	t.Helper()
	out, err := svc.Do("snapshot", map[string]any{"tabId": tabID})
	if err != nil {
		t.Fatalf("快照失败: %v", err)
	}
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("快照返回类型异常: %T", out)
	}
	return snapResult{
		URL:          m["url"].(string),
		Title:        m["title"].(string),
		Text:         m["text"].(string),
		Elements:     m["elements"].([]snapElement),
		ElementCount: m["elementCount"].(int),
	}
}

// fakeCtx 只实现 Service 实际用到的插件能力，其余方法在测试里不应被调用。
type fakeCtx struct{ dir string }

func (f *fakeCtx) Logf(format string, args ...any) {
	_ = fmt.Sprintf(format, args...)
}
func (f *fakeCtx) DataDir() string                   { return f.dir }
func (f *fakeCtx) HostPath(p string) string          { return p }
func (f *fakeCtx) Locale(*http.Request) string       { return "zh-CN" }
func (f *fakeCtx) SettingGet(string) (string, error) { return "", fmt.Errorf("未配置") }
func (f *fakeCtx) SettingSet(string, string) error   { return nil }
func (f *fakeCtx) RegisterRoute(string, string, http.HandlerFunc) {
}
func (f *fakeCtx) RegisterPublicRoute(string, string, http.HandlerFunc) {
}
func (f *fakeCtx) RegisterCron(string, func())     {}
func (f *fakeCtx) ReadFile(string) ([]byte, error) { return nil, fmt.Errorf("unused") }
func (f *fakeCtx) WriteFile(string, []byte) error  { return fmt.Errorf("unused") }
func (f *fakeCtx) Fetch(string, string, map[string]string, []byte) (int, []byte, error) {
	return 0, nil, fmt.Errorf("unused")
}
func (f *fakeCtx) RegisterMCPToolWithOptions(string, string, map[string]any, sdk.MCPToolOptions, func(map[string]any) (string, error)) {
}
func (f *fakeCtx) RegisterInheritedMCP(sdk.InheritedMCP) error { return nil }
func (f *fakeCtx) SubscribeEvent(string, func(map[string]any)) {}
func (f *fakeCtx) SetMenuBadge(int)                            {}
func (f *fakeCtx) RegisterDNSProvider(string, string, []sdk.FieldDef, func(map[string]string) (sdk.DNSProvider, error)) {
}
func (f *fakeCtx) RegisterDeployTarget(string, string, []sdk.FieldDef, func(sdk.DeployArgs) (string, error)) {
}
func (f *fakeCtx) Notify(string, string, string, string) {}
func (f *fakeCtx) SSHExec(uint, string, int) (string, int, error) {
	return "", -1, nil
}
func (f *fakeCtx) SSHExecStream(uint, string, int, func([]byte)) (int, error) {
	return -1, nil
}
func (f *fakeCtx) SSHExecStreamCtx(context.Context, uint, string, int, func([]byte)) (int, error) {
	return -1, nil
}
