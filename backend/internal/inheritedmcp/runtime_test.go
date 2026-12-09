package inheritedmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/mcp"
)

// fakeMCP 最小 Streamable HTTP MCP Server：initialize / tools/list / tools/call。
type fakeMCP struct {
	mu       sync.Mutex
	tools    []extmcp.ToolSpec
	calls    []string
	lastAuth string
}

func newFakeMCP(t *testing.T) (*fakeMCP, *httptest.Server) {
	t.Helper()
	f := &fakeMCP{tools: []extmcp.ToolSpec{
		{Name: "search", Description: "搜索 Cloudflare API", InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		}},
		{Name: "execute", Description: "执行 Cloudflare API", InputSchema: map[string]any{"type": "object"}},
	}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.lastAuth = r.Header.Get("Authorization")
		f.mu.Unlock()
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			writeTestJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"protocolVersion": "2025-06-18",
				"serverInfo":      map[string]any{"name": "fake"},
			}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			f.mu.Lock()
			tools := append([]extmcp.ToolSpec(nil), f.tools...)
			f.mu.Unlock()
			writeTestJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": tools}})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			f.mu.Lock()
			f.calls = append(f.calls, name)
			f.mu.Unlock()
			writeTestJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": "echo:" + name}},
			}})
		default:
			writeTestJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		}
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

func (f *fakeMCP) setTools(tools []extmcp.ToolSpec) {
	f.mu.Lock()
	f.tools = tools
	f.mu.Unlock()
}

func writeTestJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func testDef(url string) Def {
	return Def{
		ID: "official", Name: "Official MCP", Transport: "http", URL: url,
		AuthMode: "bearer", Token: "tok",
		AllowPrivate:  true, // httptest 监听 127.0.0.1
		ReadOnlyTools: []string{"search"},
	}
}

func TestSyncRegistersToolsAndCalls(t *testing.T) {
	f, ts := newFakeMCP(t)
	reg := mcp.NewRegistry()
	r := New("demo", "Demo", t.TempDir(), reg)
	if err := r.Add(testDef(ts.URL)); err != nil {
		t.Fatalf("Add 失败: %v", err)
	}
	st, err := r.Sync(context.Background(), "official")
	if err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}
	if st.ToolCount != 2 || st.SyncedAt.IsZero() {
		t.Fatalf("同步状态不符: %+v", st)
	}

	search := reg.Get("demo_official_search")
	if search == nil {
		t.Fatal("未注册 demo_official_search")
	}
	if search.Owner != "demo" || search.Group != "plugin:demo" || search.GroupLabel != "Demo" || search.Category != "demo" {
		t.Fatalf("工具归属/分组不符: %+v", search)
	}
	if search.Mutating {
		t.Fatal("search 应被声明为只读")
	}
	execute := reg.Get("demo_official_execute")
	if execute == nil || !execute.Mutating {
		t.Fatalf("execute 应默认按处置类: %+v", execute)
	}

	res, err := search.CallCtx(context.Background(), map[string]any{"q": "zones"})
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "[继承 MCP · Official MCP · search]") ||
		!strings.Contains(res.Content[0].Text, "echo:search") {
		t.Fatalf("调用结果不符: %+v", res.Content)
	}
	f.mu.Lock()
	auth := f.lastAuth
	calls := append([]string(nil), f.calls...)
	f.mu.Unlock()
	if auth != "Bearer tok" {
		t.Fatalf("鉴权头应为 Bearer tok，实际 %q", auth)
	}
	if len(calls) != 1 || calls[0] != "search" {
		t.Fatalf("远端调用记录不符: %v", calls)
	}

	r.Stop()
	if reg.Get("demo_official_search") != nil || reg.Get("demo_official_execute") != nil {
		t.Fatal("Stop 后应摘除继承工具")
	}
}

func TestStartUsesSnapshotWhenRemoteDown(t *testing.T) {
	_, ts := newFakeMCP(t)
	dir := t.TempDir()
	url := ts.URL

	reg1 := mcp.NewRegistry()
	r1 := New("demo", "Demo", dir, reg1)
	if err := r1.Add(testDef(url)); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.Sync(context.Background(), "official"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	r1.Stop()
	ts.Close()

	reg2 := mcp.NewRegistry()
	r2 := New("demo", "Demo", dir, reg2)
	if err := r2.Add(testDef(url)); err != nil {
		t.Fatal(err)
	}
	r2.Start()
	if reg2.Get("demo_official_search") == nil {
		t.Fatal("Start 应先从磁盘快照注册工具（不依赖网络）")
	}
	waitFor(t, 5*time.Second, func() bool {
		sts := r2.Statuses()
		return len(sts) == 1 && sts[0].Error != ""
	}, "远端不可用应记录同步错误")
	r2.Stop()
}

func TestSnapshotToolsLazyConnect(t *testing.T) {
	_, ts := newFakeMCP(t)
	dir := t.TempDir()
	url := ts.URL

	reg1 := mcp.NewRegistry()
	r1 := New("demo", "Demo", dir, reg1)
	if err := r1.Add(testDef(url)); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.Sync(context.Background(), "official"); err != nil {
		t.Fatal(err)
	}
	r1.Stop()

	// 新运行时先由快照注册工具；调用本身应按需建立远端会话，不依赖异步刷新先完成。
	reg2 := mcp.NewRegistry()
	r2 := New("demo", "Demo", dir, reg2)
	if err := r2.Add(testDef(url)); err != nil {
		t.Fatal(err)
	}
	r2.Start()
	tool := reg2.Get("demo_official_search")
	if tool == nil {
		t.Fatal("快照工具未注册")
	}
	res, err := tool.CallCtx(context.Background(), map[string]any{"q": "x"})
	if err != nil {
		t.Fatalf("快照工具按需连接失败: %v", err)
	}
	if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "echo:search") {
		t.Fatalf("调用结果不符: %+v", res.Content)
	}
	r2.Stop()
}

func TestMaxToolsRejects(t *testing.T) {
	_, ts := newFakeMCP(t)
	reg := mcp.NewRegistry()
	r := New("demo", "Demo", t.TempDir(), reg)
	def := testDef(ts.URL)
	def.MaxTools = 1
	if err := r.Add(def); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Sync(context.Background(), "official"); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("超过 MaxTools 应拒绝同步，实际 err=%v", err)
	}
	if reg.Get("demo_official_search") != nil {
		t.Fatal("超限时不应注册任何工具")
	}
	sts := r.Statuses()
	if len(sts) != 1 || !strings.Contains(sts[0].Error, "超过上限") {
		t.Fatalf("状态应记录超限错误: %+v", sts)
	}
	r.Stop()
}

func TestSyncReplacesChangedToolSet(t *testing.T) {
	f, ts := newFakeMCP(t)
	reg := mcp.NewRegistry()
	r := New("demo", "Demo", t.TempDir(), reg)
	if err := r.Add(testDef(ts.URL)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Sync(context.Background(), "official"); err != nil {
		t.Fatal(err)
	}
	if reg.Get("demo_official_execute") == nil {
		t.Fatal("首次同步应包含 execute")
	}
	f.setTools([]extmcp.ToolSpec{{Name: "search", Description: "搜索"}})
	if _, err := r.Sync(context.Background(), "official"); err != nil {
		t.Fatal(err)
	}
	if reg.Get("demo_official_execute") != nil {
		t.Fatal("远端移除的工具应从注册表摘除")
	}
	if reg.Get("demo_official_search") == nil {
		t.Fatal("远端保留的工具应继续可用")
	}
	r.Stop()
}

func TestAddRejectsStdioAndBadConfig(t *testing.T) {
	r := New("demo", "Demo", t.TempDir(), mcp.NewRegistry())
	if err := r.Add(Def{ID: "local", Name: "Local", Transport: "stdio", URL: "x"}); err == nil ||
		!strings.Contains(err.Error(), "http/sse") {
		t.Fatalf("stdio 应被拒绝，实际 err=%v", err)
	}
	if err := r.Add(Def{ID: "Bad-ID", Name: "Bad", Transport: "http", URL: "https://example.com/mcp"}); err == nil {
		t.Fatal("非法 ID 应被拒绝")
	}
	if err := r.Add(testDef("https://example.com/mcp")); err != nil {
		t.Fatalf("合法配置不应失败: %v", err)
	}
	if err := r.Add(testDef("https://example.com/mcp")); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("重复 ID 应被拒绝，实际 err=%v", err)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}
