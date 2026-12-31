package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/bus"
	certdns "zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	sdk "zjpanel/backend/sdk/plugin"
)

// managerFakeMCP 最小 Streamable HTTP MCP Server（tools/list + tools/call）。
type managerFakeMCP struct {
	mu       sync.Mutex
	lastAuth string
}

func newManagerFakeMCP(t *testing.T) (*managerFakeMCP, *httptest.Server) {
	t.Helper()
	f := &managerFakeMCP{}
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
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			mustJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"protocolVersion": "2025-06-18", "serverInfo": map[string]any{"name": "fake"},
			}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			mustJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []map[string]any{
				{"name": "search", "description": "搜索", "inputSchema": map[string]any{"type": "object"}},
				{"name": "execute", "description": "执行", "inputSchema": map[string]any{"type": "object"}},
			}}})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			mustJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": "echo:" + name}},
			}})
		default:
			mustJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		}
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

func mustJSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

// imcpTestPlugin 在 OnInit 里声明一个继承 MCP。
type imcpTestPlugin struct{ def sdk.InheritedMCP }

func (p *imcpTestPlugin) Meta() sdk.Meta {
	return sdk.Meta{ID: "imcptest", Name: "IMCP Test", Version: "0.0.1"}
}
func (p *imcpTestPlugin) OnInit(ctx sdk.Context) error { return ctx.RegisterInheritedMCP(p.def) }
func (p *imcpTestPlugin) OnShutdown()                  {}

func TestManagerInheritedMCPLifecycle(t *testing.T) {
	fake, ts := newManagerFakeMCP(t)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.PluginRecord{}, &model.PluginSetting{}, &model.Setting{}); err != nil {
		t.Fatal(err)
	}
	cfg := &pkg.Config{DataDir: t.TempDir(), AppDir: t.TempDir()}
	reg := mcp.NewRegistry()
	mcp.RegisterMetaTools(reg)
	m := New(cfg, db, pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef")), bus.New(), reg,
		certdns.NewDNSRegistry(), targets.NewTargetRegistry(),
		func(string, func()) any { return nil }, func(any) {})
	m.RegisterBuiltin(func() sdk.Plugin {
		return &imcpTestPlugin{def: sdk.InheritedMCP{
			ID: "official", Name: "Official MCP", Transport: "http", URL: ts.URL,
			AuthMode: "bearer", Token: "tok", AllowPrivate: true,
			ReadOnlyTools: []string{"search"}, MaxTools: 100,
		}}
	})
	if err := m.Enable("imcptest"); err != nil {
		t.Fatalf("Enable 失败: %v", err)
	}
	waitPlugin(t, 5*time.Second, func() bool { return reg.Get("imcptest_official_search") != nil }, "继承工具未注册")

	search := reg.Get("imcptest_official_search")
	if search == nil || search.Mutating || search.Owner != "imcptest" || search.Group != "plugin:imcptest" {
		t.Fatalf("继承工具属性不符: %+v", search)
	}
	if exec := reg.Get("imcptest_official_execute"); exec == nil || !exec.Mutating {
		t.Fatalf("execute 应默认处置类: %+v", exec)
	}
	fake.mu.Lock()
	auth := fake.lastAuth
	fake.mu.Unlock()
	if auth != "Bearer tok" {
		t.Fatalf("鉴权头不符: %q", auth)
	}

	// PluginInfo 应带出同步状态（plugin_manage list / 插件页共用）。
	var info *PluginInfo
	for _, it := range m.List() {
		if it.ID == "imcptest" {
			cp := it
			info = &cp
			break
		}
	}
	if info == nil || len(info.InheritedMCP) != 1 || info.InheritedMCP[0].ToolCount != 2 {
		t.Fatalf("插件清单缺少继承 MCP 状态: %+v", info)
	}

	if _, err := m.SyncInheritedMCP(context.Background(), "imcptest", "official"); err != nil {
		t.Fatalf("手动同步失败: %v", err)
	}

	// 走真实 /mcp 的 call_tool 路径：继承工具必须可调，且 read Key 不能调处置类 execute。
	panelMCP := mcp.NewServer(reg)
	if isErr, text := callPanelTool(t, panelMCP, "read", "imcptest_official_search", map[string]any{"q": "x"}); isErr || !strings.Contains(text, "echo:search") {
		t.Fatalf("read Key 调用 search 失败: isErr=%v text=%q", isErr, text)
	}
	if isErr, _ := callPanelTool(t, panelMCP, "read", "imcptest_official_execute", nil); !isErr {
		t.Fatal("read Key 不应能调用处置类 execute")
	}
	if isErr, text := callPanelTool(t, panelMCP, "write", "imcptest_official_execute", nil); isErr || !strings.Contains(text, "echo:execute") {
		t.Fatalf("write Key 调用 execute 失败: isErr=%v text=%q", isErr, text)
	}

	if err := m.Disable("imcptest"); err != nil {
		t.Fatalf("Disable 失败: %v", err)
	}
	if reg.Get("imcptest_official_search") != nil || reg.Get("imcptest_official_execute") != nil {
		t.Fatal("停用插件后继承工具应被摘除")
	}
	// 停用后迟到的异步刷新不能把工具加回来。
	time.Sleep(150 * time.Millisecond)
	if reg.Get("imcptest_official_search") != nil {
		t.Fatal("停用后迟到的同步不应重新注册工具")
	}
}

func callPanelTool(t *testing.T, srv *mcp.Server, scope, tool string, args map[string]any) (bool, string) {
	t.Helper()
	inner, _ := json.Marshal(map[string]any{"name": tool, "arguments": args})
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_tool","arguments":%s}}`, inner)
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body)).
		WithContext(mcp.WithCaller(context.Background(), mcp.Caller{Scope: scope}))
	rr := httptest.NewRecorder()
	srv.Handler()(rr, req)
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析 /mcp 响应失败: %v body=%s", err, rr.Body.String())
	}
	if len(out.Result.Content) == 0 {
		return out.Result.IsError, ""
	}
	return out.Result.IsError, out.Result.Content[0].Text
}

func waitPlugin(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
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
