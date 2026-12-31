package extmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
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
	listDelay   time.Duration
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
			f.mu.Lock()
			delay := f.listDelay
			f.mu.Unlock()
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-r.Context().Done():
					return
				}
			}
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
	// 插件继承 MCP 的 prefix 可能很长（插件 ID + 声明 ID），必须仍压进 64。
	hugePrefix := strings.Repeat("p", 60) + "_"
	huge := ComposeToolName(hugePrefix, "execute")
	if len(huge) > 64 || huge != ComposeToolName(hugePrefix, "execute") {
		t.Fatalf("超长 prefix 命名不符: len=%d name=%s", len(huge), huge)
	}
}

func TestProviderSyncToolsFilterAndCall(t *testing.T) {
	f, ts := newFakeMCP(t)
	p, db, _, _ := newTestProvider(t)
	srv := Server{
		ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll,
		ReadOnlyTools: []string{"safe_read"},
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

func TestProviderNoToolCap(t *testing.T) {
	f, ts := newFakeMCP(t)
	f.mu.Lock()
	f.tools = make([]ToolSpec, 0, 80)
	for i := 0; i < 80; i++ {
		f.tools = append(f.tools, ToolSpec{Name: fmt.Sprintf("tool_%02d", i), Description: "批量工具"})
	}
	f.mu.Unlock()
	p, _, _, _ := newTestProvider(t)
	srv := Server{ID: "many", Name: "Many", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll}
	if err := p.SaveConfig(Config{Version: 1, Servers: []Server{srv}}); err != nil {
		t.Fatalf("保存配置失败: %v", err)
	}
	if got := len(p.AllTools()); got != 80 {
		t.Fatalf("工具数量被截断: got=%d want=80", got)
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
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll}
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
	defer p2.CloseAll()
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

// TestProviderStartAutoSyncsEnabled Start 仅加载快照不阻塞，已启用 Server 在后台自动刷新；停用 Server 不拉取。
func TestProviderStartAutoSyncsEnabled(t *testing.T) {
	f, ts := newFakeMCP(t)
	f.mu.Lock()
	f.listDelay = 500 * time.Millisecond
	wantTools := len(f.tools)
	f.mu.Unlock()

	db := testDB(t)
	box := pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	dir := t.TempDir()
	srv := Server{ID: "fake", Name: "Fake", Enabled: true, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll}
	off := Server{ID: "off", Name: "Off", Enabled: false, Transport: TransportHTTP, URL: ts.URL,
		AuthMode: AuthNone, AllowPrivate: true, ToolMode: ToolModeAll}
	if err := saveConfig(db, Config{Version: 1, Servers: []Server{srv, off}}); err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}
	p := New(db, box, dir)
	defer p.CloseAll()
	start := time.Now()
	p.Start()
	if d := time.Since(start); d >= 400*time.Millisecond {
		t.Fatalf("Start 等待了远端同步，耗时 %v", d)
	}
	if st := p.Status("fake"); !st.SyncedAt.IsZero() {
		t.Fatalf("Start 返回时不应已完成同步: %+v", st)
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.Status("fake").SyncedAt.IsZero() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	st := p.Status("fake")
	if st.ToolCount != wantTools || st.SyncedAt.IsZero() || st.Stale {
		t.Fatalf("启动自动同步异常: %+v", st)
	}
	if ost := p.Status("off"); ost.ToolCount != 0 || !ost.SyncedAt.IsZero() {
		t.Fatalf("停用 Server 不应自动同步: %+v", ost)
	}
}

// TestProviderStatusStaleAfterSevenDays 已启用 Server 的快照超过 7 天标 stale；刚同步、停用或未同步不标。
func TestProviderStatusStaleAfterSevenDays(t *testing.T) {
	p, _, _, _ := newTestProvider(t)
	mk := func(id string, enabled bool) Server {
		return Server{ID: id, Name: id, Enabled: enabled, Transport: TransportHTTP,
			URL: "https://example.com/mcp", ToolMode: ToolModeAll}
	}
	p.ResetForTest(Config{Version: 1, Servers: []Server{mk("fresh", true), mk("old", true), mk("off", false)}})
	now := time.Now()
	oldAt := now.Add(-syncStaleAfter - time.Hour)
	p.SetCacheForTest(CacheEntry{SyncedAt: now.Add(-time.Hour)}, "fresh")
	p.SetCacheForTest(CacheEntry{SyncedAt: oldAt}, "old")
	p.SetCacheForTest(CacheEntry{SyncedAt: oldAt}, "off")
	if !p.Status("old").Stale {
		t.Fatalf("超过 7 天未同步应标过期: %+v", p.Status("old"))
	}
	if p.Status("fresh").Stale {
		t.Fatalf("刚同步不应标过期: %+v", p.Status("fresh"))
	}
	if p.Status("off").Stale {
		t.Fatalf("停用 Server 不应标过期: %+v", p.Status("off"))
	}
	foundOld := false
	for _, v := range p.View() {
		switch v.ID {
		case "old":
			foundOld = true
			if !v.Status.Stale {
				t.Fatalf("View 未透传 stale: %+v", v.Status)
			}
		case "fresh":
			if v.Status.Stale {
				t.Fatalf("View 误标过期: %+v", v.Status)
			}
		}
	}
	if !foundOld {
		t.Fatal("View 缺少 old Server")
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
		AuthMode: AuthBearer, Token: "secret-token", AllowPrivate: true}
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

func TestSSEClientRoundTrip(t *testing.T) {
	msgs := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: endpoint\ndata: /message\n\n")
			if fl != nil {
				fl.Flush()
			}
			for {
				select {
				case m := <-msgs:
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", m)
					if fl != nil {
						fl.Flush()
					}
				case <-r.Context().Done():
					return
				}
			}
		case "/message":
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.WriteHeader(http.StatusAccepted)
			if len(req.ID) == 0 || string(req.ID) == "null" {
				return
			}
			out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
			switch req.Method {
			case "initialize":
				out["result"] = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}}
			case "tools/list":
				out["result"] = map[string]any{"tools": []any{
					map[string]any{"name": "echo", "description": "echo", "inputSchema": map[string]any{"type": "object"}},
				}}
			case "tools/call":
				out["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}
			default:
				out["result"] = map[string]any{}
			}
			b, _ := json.Marshal(out)
			msgs <- string(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := newSSEClient(Server{ID: "sse", Transport: TransportSSE, URL: srv.URL + "/sse", TimeoutSec: 10, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tools, proto, err := c.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) == 0 || proto == "" {
		t.Fatalf("SSE tools/list 不符: %+v proto=%s", tools, proto)
	}
	res, err := c.CallTool(ctx, "echo", map[string]any{"text": "hi"}, nil)
	if err != nil || len(res.Content) == 0 || res.Content[0].Text != "ok" {
		t.Fatalf("SSE tools/call 不符: %+v %v", res, err)
	}
}

func TestParseImportFormats(t *testing.T) {
	raw := `{
	  "mcpServers": {
	    "github": {
	      "command": "npx",
	      "args": ["-y", "@modelcontextprotocol/server-github"],
	      "env": {"GITHUB_TOKEN": "ghp_secret", "LOG_LEVEL": "info", "PATH": "/usr/local/bin"}
	    },
	    "remote": {
	      "url": "https://api.githubcopilot.com/mcp/",
	      "headers": {"Authorization": "Bearer pat_x", "X-MCP-Toolsets": "repos,issues"}
	    }
	  }
	}`
	servers, err := ParseImportJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 2 {
		t.Fatalf("server 数不符: %d", len(servers))
	}
	var gh, remote Server
	for _, s := range servers {
		switch s.ID {
		case "github":
			gh = s
		case "remote":
			remote = s
		}
	}
	if gh.Transport != TransportStdio || gh.Command != "npx" || len(gh.Args) != 2 {
		t.Fatalf("stdio 解析不符: %+v", gh)
	}
	if gh.Env["LOG_LEVEL"] != "info" || gh.Env["PATH"] == "" || gh.SecretEnv["GITHUB_TOKEN"] != "ghp_secret" {
		t.Fatalf("env 分类不符: %+v %+v", gh.Env, gh.SecretEnv)
	}
	if remote.Transport != TransportHTTP || remote.URL == "" {
		t.Fatalf("远程解析不符: %+v", remote)
	}
	if remote.SecretHeaders["Authorization"] == "" || remote.Headers["X-MCP-Toolsets"] == "" {
		t.Fatalf("header 分类不符: %+v %+v", remote.Headers, remote.SecretHeaders)
	}

	// VS Code 的 servers + 显式 type
	vs, err := ParseImportJSON(`{"servers":{"local":{"type":"stdio","command":"uvx","args":["demo"]}}}`)
	if err != nil || len(vs) != 1 || vs[0].Transport != TransportStdio {
		t.Fatalf("VS Code 解析失败: %+v %v", vs, err)
	}
	// 兼容 serverUrl / transport 对象
	alt, err := ParseImportJSON(`{"mcpServers":{"alt":{"serverUrl":"https://example.com/mcp","transport":{"type":"sse"}}}}`)
	if err != nil || len(alt) != 1 || alt[0].Transport != TransportSSE || alt[0].URL == "" {
		t.Fatalf("serverUrl/transport 对象解析失败: %+v %v", alt, err)
	}
}

func TestImportJSONRequiresStdioToggle(t *testing.T) {
	p, _, _, _ := newTestProvider(t)
	_, err := p.ImportJSON(`{"mcpServers":{"local":{"command":"echo","args":["hi"]}}}`, ImportOptions{})
	if err == nil || !strings.Contains(err.Error(), "允许 stdio") {
		t.Fatalf("stdio 未拦截: %v", err)
	}
}

func TestSaveStdioConfigGate(t *testing.T) {
	p, _, _, _ := newTestProvider(t)
	mk := func(allow bool) Config {
		return Config{Version: 1, AllowStdio: allow, Servers: []Server{{
			ID: "local", Name: "Local", Enabled: false, Transport: TransportStdio,
			Command: "echo", Args: []string{"hi"}, Env: map[string]string{"FOO": "bar"},
		}}}
	}
	if err := p.SaveConfig(mk(true)); err != nil {
		t.Fatalf("开启 allowStdio 后保存失败: %v", err)
	}
	if !p.AllowStdio() || len(p.View()) != 1 || p.View()[0].Command != "echo" {
		t.Fatalf("stdio 配置回读不符: %+v", p.View())
	}
	if err := p.SaveConfig(mk(false)); err == nil {
		t.Fatal("关闭 allowStdio 但保留 stdio Server 时应拒绝")
	}
}

func TestStdioClientRoundTrip(t *testing.T) {
	c, err := newStdioClient(Server{ID: "local", Transport: TransportStdio, Command: os.Args[0],
		Args: []string{"-test.run=TestStdioHelperProcess"}}, map[string]string{"GO_WANT_HELPER_PROCESS": "1"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tools, proto, err := c.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || proto == "" {
		t.Fatalf("stdio tools/list 不符: %+v proto=%s", tools, proto)
	}
	res, err := c.CallTool(ctx, "echo", map[string]any{"text": "hi"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "echo") {
		t.Fatalf("stdio tools/call 不符: %+v", res.Content)
	}
}

// TestStdioHelperProcess 既是普通测试（直接返回），也是子进程里的假 stdio MCP Server。
func TestStdioHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	enc := json.NewEncoder(os.Stdout)
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			}})
		case "notifications/initialized":
		case "tools/list":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "echo", "inputSchema": map[string]any{"type": "object"}},
				map[string]any{"name": "write", "description": "write", "inputSchema": map[string]any{"type": "object"}},
			}}})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("%s:%v", name, req.Params["arguments"])}},
			}})
		}
	}
	os.Exit(0)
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
