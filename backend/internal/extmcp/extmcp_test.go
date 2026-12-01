package extmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.Setting{}, &model.AuditLog{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// fakeMCP 一个最小 MCP Server：JSON 响应 + 可选 SSE + 会话过期模拟。
type fakeMCP struct {
	mu          sync.Mutex
	session     string
	expireFirst bool
	expired     bool
	tools       []ToolSpec
	lastAuth    string
	slow        time.Duration
}

func newFakeMCP(t *testing.T) (*fakeMCP, *httptest.Server) {
	t.Helper()
	f := &fakeMCP{
		session: "sess-1",
		tools: []ToolSpec{
			{Name: "safe_read", Description: "只读查询"},
			{Name: "write_it", Description: "写操作"},
			{Name: "sse_echo", Description: "SSE 返回"},
			{Name: "err_tool", Description: "返回业务错误"},
			{Name: "slow_tool", Description: "慢调用"},
		},
	}
	f.tools[0].Annotations.ReadOnlyHint = true
	f.tools[1].Annotations.DestructiveHint = true

	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusOK)
			return
		}
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.lastAuth = r.Header.Get("Authorization")
		session := f.session
		expire := f.expireFirst && !f.expired
		f.mu.Unlock()

		if req.Method == "initialize" {
			f.mu.Lock()
			f.session = "sess-2"
			cur := f.session
			f.mu.Unlock()
			w.Header().Set("Mcp-Session-Id", cur)
			writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"protocolVersion": "2025-06-18", "serverInfo": map[string]any{"name": "fake"},
			}})
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != session {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if expire && req.Method == "tools/list" {
			f.mu.Lock()
			f.expired = true
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound) // 触发客户端重建会话
			return
		}
		switch req.Method {
		case "tools/list":
			writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": listToolsResult{Tools: f.tools}})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			switch name {
			case "slow_tool":
				select {
				case <-time.After(f.slow):
				case <-r.Context().Done():
					return
				}
			case "err_tool":
				writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": callToolResult{
					Content: []callContent{{Type: "text", Text: "boom"}}, IsError: true,
				}})
				return
			case "sse_echo":
				w.Header().Set("Content-Type", "text/event-stream")
				payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": callToolResult{
					Content: []callContent{{Type: "text", Text: "sse ok"}},
				}})
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
				return
			}
			writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": callToolResult{
				Content: []callContent{{Type: "text", Text: "ok from " + name}},
			}})
		default:
			writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
		}
	}
	ts := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(ts.Close)
	return f, ts
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newTestProvider(t *testing.T) (*Provider, *gorm.DB, *pkg.SecretBox, string) {
	t.Helper()
	db := testDB(t)
	box := pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	dir := t.TempDir()
	p := New(db, box, dir)
	p.Start()
	return p, db, box, dir
}

func TestNaming(t *testing.T) {
	name := ExposedName("github", "search_repositories")
	if name != "ext_github_search_repositories" {
		t.Fatalf("暴露名不符: %s", name)
	}
	long := ExposedName("a_rather_long_server_id", strings.Repeat("very_long_tool_name_", 4))
	if len(long) > 64 {
		t.Fatalf("暴露名超长: %d", len(long))
	}
	if ExposedName("a_rather_long_server_id", strings.Repeat("very_long_tool_name_", 4)) != long {
		t.Fatal("截断结果不确定")
	}
	if ExposedName("s", "a b/c") != "ext_s_a_b_c" {
		t.Fatalf("清洗不符: %s", ExposedName("s", "a b/c"))
	}
}

func TestProviderSyncToolsFilterAndCall(t *testing.T) {
	f, ts := newFakeMCP(t)
	p, db, _, _ := newTestProvider(t)
	srv := Server{
		ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll,
		ReadOnlyTools: []string{"safe_read"}, MaxTools: 20,
	}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatalf("保存配置失败: %v", err)
	}
	if got := len(p.AllTools()); got != len(f.tools) {
		t.Fatalf("工具数不符: %d", got)
	}
	// observe：只剩人工标记只读的工具
	observe := p.Tools("observe", false)
	if len(observe) != 1 || observe[0].Remote != "safe_read" {
		t.Fatalf("observe 过滤错误: %+v", observe)
	}
	// 后台 auto：默认仍只允许只读
	bg := p.Tools("auto", true)
	if len(bg) != 1 {
		t.Fatalf("后台未降级为只读: %+v", bg)
	}
	// 人工 auto：全部工具
	auto := p.Tools("auto", false)
	if len(auto) != len(f.tools) {
		t.Fatalf("auto 工具数不符: %d", len(auto))
	}
	// 调用
	res, err := p.Call(context.Background(), ExposedName("fake", "safe_read"), map[string]any{})
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "ok from safe_read") {
		t.Fatalf("结果不符: %+v", res)
	}
	// SSE 响应解析
	res, err = p.Call(context.Background(), ExposedName("fake", "sse_echo"), nil)
	if err != nil || !strings.Contains(res.Content[0].Text, "sse ok") {
		t.Fatalf("SSE 结果不符: %+v err=%v", res, err)
	}
	// 业务错误不触发熔断
	res, err = p.Call(context.Background(), ExposedName("fake", "err_tool"), nil)
	if err != nil || !res.IsError {
		t.Fatalf("IsError 未保留: %+v err=%v", res, err)
	}
	// 配置持久化
	var setting model.Setting
	if err := db.Where("key = ?", SettingKey).First(&setting).Error; err != nil {
		t.Fatalf("配置未落库: %v", err)
	}
	if strings.Contains(setting.Value, "Bearer") {
		t.Fatal("配置包含明文鉴权值")
	}
}

func TestProviderBackgroundAllow(t *testing.T) {
	f, ts := newFakeMCP(t)
	p, _, _, _ := newTestProvider(t)
	srv := Server{ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll, ReadOnlyTools: []string{"safe_read"}, AllowBackgroundAuto: true}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatal(err)
	}
	if got := len(p.Tools("auto", true)); got != len(f.tools) {
		t.Fatalf("后台显式允许后仍被过滤: %d", got)
	}
}

func TestProviderSessionExpiryReconnect(t *testing.T) {
	f, ts := newFakeMCP(t)
	f.expireFirst = true
	p, _, _, _ := newTestProvider(t)
	srv := Server{ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll, MaxTools: 20}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if len(p.AllTools()) == 0 {
		t.Fatal("会话过期后未成功重建并拉取工具")
	}
}

func TestProviderRestartPreloadAndImmutableID(t *testing.T) {
	_, ts := newFakeMCP(t)
	p, db, box, dir := newTestProvider(t)
	srv := Server{ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll, ReadOnlyTools: []string{"safe_read"}}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatal(err)
	}
	// 重启：只加载配置与磁盘快照，不做网络请求也能恢复工具表（confirm 挂起单可找回）
	p2 := New(db, box, dir)
	p2.Start()
	if len(p2.AllTools()) == 0 {
		t.Fatal("重启预热失败：工具表为空")
	}
	// 修改 ID 必须被拒（同名同 URL 视为重命名）
	renamed := srv
	renamed.ID = "fake2"
	if err := p2.SaveConfig(Config{Version: 1, Servers: []Server{renamed}}); err == nil || !strings.Contains(err.Error(), "不可修改") {
		t.Fatalf("未拦截 ID 修改: %v", err)
	}
	// 带 PrevID 的非法改名同样被拒
	renamed.PrevID = "fake"
	if err := p2.SaveConfig(Config{Version: 1, Servers: []Server{renamed}}); err == nil {
		t.Fatal("PrevID 改名未被拒")
	}
}

func TestProviderCallCancel(t *testing.T) {
	f, ts := newFakeMCP(t)
	f.slow = 10 * time.Second
	p, _, _, _ := newTestProvider(t)
	srv := Server{ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll, TimeoutSec: 10}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := p.Call(ctx, ExposedName("fake", "slow_tool"), nil); err == nil {
		t.Fatal("预期取消错误")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("取消未及时生效: %v", d)
	}
}

func TestTestEndpointDraftReusesToken(t *testing.T) {
	f, ts := newFakeMCP(t)
	p, _, _, _ := newTestProvider(t)
	srv := Server{ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthBearer, Token: "secret-token", AllowPrivate: true, MaxTools: 20}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatal(err)
	}
	// 与保存后第二次调用一致：draft Token 留空应复用旧密文
	res := p.Test(context.Background(), Server{ID: "fake", Name: "Fake", Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthBearer, AllowPrivate: true})
	if !res.OK {
		t.Fatalf("草稿测试失败: %s", res.Error)
	}
	if f.lastAuth != "Bearer secret-token" {
		t.Fatalf("未复用旧 Token，实际: %s", f.lastAuth)
	}
	// 鉴权字段变更（bearer → header.X-Api-Key）后 Token 留空必须报错，不能拿旧密文硬解
	bad := srv
	bad.AuthMode = AuthHeader
	bad.AuthHeader = "X-Api-Key"
	bad.Token = ""
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{bad}}); err == nil {
		t.Fatal("鉴权方式变更后 Token 留空未被拒绝")
	}
}

func TestSSRFGuards(t *testing.T) {
	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", true},
		{"10.1.2.3", true},
		{"172.16.0.1", true},
		{"192.168.1.1", true},
		{"169.254.169.254", true},
		{"100.64.0.1", true},
		{"0.0.0.0", true},
		{"8.8.8.8", false},
		{"1.1.1.1", false},
		{"::1", true},
		{"fe80::1", true},
		{"fd00::1", true},
		{"2606:4700:4700::1111", false},
	} {
		if got := isBlockedIP(net.ParseIP(tc.ip)); got != tc.want {
			t.Errorf("isBlockedIP(%s)=%v, want %v", tc.ip, got, tc.want)
		}
	}
	for _, host := range []string{"localhost", "foo.localhost", "127.0.0.1", "10.0.0.1", "[::1]"} {
		if err := checkHostLiteral(host); err == nil {
			t.Errorf("checkHostLiteral(%s) 应被拒绝", host)
		}
	}
	for _, host := range []string{"api.githubcopilot.com", "8.8.8.8", "2606:4700:4700::1111"} {
		if err := checkHostLiteral(host); err != nil {
			t.Errorf("checkHostLiteral(%s) 不应被拒绝: %v", host, err)
		}
	}
}

func TestNormalizeCallResult(t *testing.T) {
	res := normalizeCallResult(callToolResult{
		Content: []callContent{
			{Type: "text", Text: "hello"},
			{Type: "image", Data: "aGVsbG8=", MimeType: "image/png"},
			{Type: "resource", Resource: &resourceContent{URI: "file://x", Text: "body"}},
		},
		StructuredContent: json.RawMessage(`{"a":1}`),
	})
	if len(res.Content) != 2 {
		t.Fatalf("内容块数不符: %+v", res.Content)
	}
	if !strings.Contains(res.Content[0].Text, "hello") || !strings.Contains(res.Content[0].Text, "body") || !strings.Contains(res.Content[0].Text, `{"a":1}`) {
		t.Fatalf("文本归一化不符: %s", res.Content[0].Text)
	}
}
