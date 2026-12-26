package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"zjpanel/backend/internal/i18n"
)

func newTestRegistry() *Registry {
	reg := NewRegistry()
	_ = reg.Register(&Tool{
		Name: "panel_info", Description: "面板概览", Owner: "core",
		Handler: func(args map[string]any) (string, error) { return `{"ok":true}`, nil },
	})
	_ = reg.Register(&Tool{
		Name: "cloudflare_list_zones", Description: "列出域名", Owner: "cloudflare",
		Category: "cloudflare", Group: "plugin:cloudflare",
		GroupLabel: "Cloudflare", GroupSummary: "域名/DNS 管理",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		Handler:     func(args map[string]any) (string, error) { return `{"zones":[]}`, nil },
	})
	_ = reg.Register(&Tool{
		Name: "cloudflare_delete_dns_record", Description: "删除 DNS 记录", Owner: "cloudflare",
		Category: "cloudflare", Group: "plugin:cloudflare",
		GroupLabel: "Cloudflare", GroupSummary: "域名/DNS 管理",
		Mutating: true, Actions: map[string]ActionSpec{
			"delete": {Mutating: true, Destructive: true, Scope: "admin", Desc: "删除"},
		},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		Handler:     func(args map[string]any) (string, error) { return `{"ok":true}`, nil },
	})
	RegisterMetaTools(reg)
	return reg
}

func TestVisibleToolsHidesPluginGroups(t *testing.T) {
	reg := newTestRegistry()
	names := map[string]bool{}
	for _, tool := range reg.VisibleTools() {
		names[tool.Name] = true
	}
	if !names["panel_info"] || !names[ExpandToolsName] || !names[CallToolName] {
		t.Fatalf("核心工具与元工具应始终可见: %+v", names)
	}
	if names["cloudflare_list_zones"] {
		t.Fatalf("收纳组工具不应出现在 tools/list")
	}
	if reg.Get(CallToolName).IsReadOnly() {
		t.Fatalf("call_tool 不能标记为只读（目标可能是写操作）")
	}
	// 核心工具也应可通过 expand_tools 展开。
	raw, err := reg.Get(ExpandToolsName).Handler(map[string]any{"group": "core"})
	if err != nil || !strings.Contains(raw, "panel_info") {
		t.Fatalf("core 组应包含核心工具: %s err=%v", raw, err)
	}
	raw, err = reg.Get(ExpandToolsName).Handler(map[string]any{"group": "all"})
	if err != nil || !strings.Contains(raw, "panel_info") || !strings.Contains(raw, "cloudflare_list_zones") {
		t.Fatalf("all 应包含核心与插件工具: %s err=%v", raw, err)
	}
}

func TestGroupsAndExpandTools(t *testing.T) {
	reg := newTestRegistry()
	groups := reg.Groups()
	if len(groups) != 1 || groups[0].Key != "plugin:cloudflare" || groups[0].ToolCount != 2 {
		t.Fatalf("组清单不符: %+v", groups)
	}
	if groups[0].Label != "Cloudflare" || groups[0].Summary != "域名/DNS 管理" {
		t.Fatalf("组元数据不符: %+v", groups[0])
	}

	expand := reg.Get(ExpandToolsName)
	if expand == nil || expand.Handler == nil {
		t.Fatalf("expand_tools 未注册")
	}
	raw, err := expand.Handler(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		OK     bool        `json:"ok"`
		Groups []GroupInfo `json:"groups"`
	}
	if json.Unmarshal([]byte(raw), &list) != nil || !list.OK || len(list.Groups) != 1 ||
		list.Groups[0].Key != "plugin:cloudflare" {
		t.Fatalf("无参 expand_tools 只应列出插件收纳组（核心工具已在 tools/list）: %s", raw)
	}
	if strings.Contains(raw, `"all"`) || strings.Contains(raw, `group="core"`) {
		t.Fatalf("无参提示不应引导展开 core/all: %s", raw)
	}
	// 没有任何插件组时，无参调用直接说明核心工具无需展开。
	coreOnly := NewRegistry()
	RegisterMetaTools(coreOnly)
	rawCore, err := coreOnly.Get(ExpandToolsName).Handler(map[string]any{})
	if err != nil || !strings.Contains(rawCore, "No plugin tool groups") || strings.Contains(rawCore, `"core"`) {
		t.Fatalf("无插件组时不应提示展开核心工具: %s err=%v", rawCore, err)
	}

	raw, err = expand.Handler(map[string]any{"group": "plugin:cloudflare"})
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		OK    bool             `json:"ok"`
		Tools []map[string]any `json:"tools"`
	}
	if json.Unmarshal([]byte(raw), &detail) != nil || !detail.OK || len(detail.Tools) != 2 {
		t.Fatalf("expand_tools 应返回组内工具定义: %s", raw)
	}
	if detail.Tools[0]["inputSchema"] == nil {
		t.Fatalf("工具定义缺少 inputSchema: %s", raw)
	}

	raw, _ = expand.Handler(map[string]any{"group": "plugin:missing"})
	// 这些提示词直接发给模型：协议面统一英文，不随用户界面语言抖动。
	if !strings.Contains(raw, "Unknown tool group") {
		t.Fatalf("未知组应返回可读错误: %s", raw)
	}
}

func TestInvokeNestedTool(t *testing.T) {
	reg := newTestRegistry()
	srv := NewServer(reg)
	called := false
	_ = reg.Register(&Tool{
		Name: "cloudflare_create_dns_record", Description: "创建 DNS 记录", Owner: "cloudflare",
		Category: "cloudflare", Group: "plugin:cloudflare", Mutating: true,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		Handler: func(args map[string]any) (string, error) {
			called = true
			if args["name"] != "a.example.com" {
				t.Fatalf("内层参数未透传: %+v", args)
			}
			return `{"ok":true}`, nil
		},
	})
	callTool := reg.Get(CallToolName)
	out, ev := srv.invoke(Caller{Scope: "write"}, callTool, map[string]any{
		"name":      "cloudflare_create_dns_record",
		"arguments": map[string]any{"name": "a.example.com"},
	})
	if out.IsError || !called {
		t.Fatalf("嵌套调用应执行目标工具: out=%+v ev=%+v", out, ev)
	}
	if ev.Tool != "cloudflare_create_dns_record" || ev.Via != CallToolName {
		t.Fatalf("审计应落到目标工具: %+v", ev)
	}
}

func TestInvokeNestedRejectsScopeAndCore(t *testing.T) {
	reg := newTestRegistry()
	srv := NewServer(reg)
	callTool := reg.Get(CallToolName)

	out, ev := srv.invoke(Caller{Scope: "read"}, callTool, map[string]any{
		"name":      "cloudflare_delete_dns_record",
		"arguments": map[string]any{"action": "delete"},
	})
	if !out.IsError || !ev.Denied {
		t.Fatalf("read Key 调写操作应被拒绝: out=%+v ev=%+v", out, ev)
	}

	// 自动处置口径同内置 Agent：危险动作默认被拦截（无论是否传 confirm），
	// 只有全局「允许自动执行危险动作」开关打开后才放行。
	out, ev = srv.invoke(Caller{Scope: "admin"}, callTool, map[string]any{
		"name":      "cloudflare_delete_dns_record",
		"arguments": map[string]any{"action": "delete"},
	})
	if !out.IsError || !ev.Denied {
		t.Fatalf("默认未开启危险动作放行时 admin 也不应执行危险动作: out=%+v ev=%+v", out, ev)
	}

	srv.SetAllowDestructive(func() bool { return true })
	out, ev = srv.invoke(Caller{Scope: "admin"}, callTool, map[string]any{
		"name":      "cloudflare_delete_dns_record",
		"arguments": map[string]any{"action": "delete"},
	})
	if out.IsError || ev.Denied {
		t.Fatalf("admin + 全局放行开关应执行危险动作: out=%+v ev=%+v", out, ev)
	}

	out, ev = srv.invoke(Caller{Scope: "admin"}, callTool, map[string]any{"name": "panel_info"})
	if out.IsError || ev.Denied {
		t.Fatalf("核心工具也应支持经 call_tool 中转: out=%+v ev=%+v", out, ev)
	}
	// 放行开关不放宽作用域：write/read 仍不能执行危险动作。
	out, ev = srv.invoke(Caller{Scope: "write"}, callTool, map[string]any{
		"name": "cloudflare_delete_dns_record", "arguments": map[string]any{"action": "delete"},
	})
	if !out.IsError || !ev.Denied {
		t.Fatalf("write 即使全局放行也不能越权执行危险动作: out=%+v ev=%+v", out, ev)
	}
	srv.SetAllowDestructive(func() bool { return false })
	out, ev = srv.invoke(Caller{Scope: "admin"}, callTool, map[string]any{
		"name": "cloudflare_delete_dns_record", "arguments": map[string]any{"action": "delete"},
	})
	if !out.IsError || !ev.Denied {
		t.Fatalf("关闭放行开关后应立即重新拦截危险动作: out=%+v ev=%+v", out, ev)
	}
}

func TestBuildGroupPrompt(t *testing.T) {
	reg := newTestRegistry()
	p := BuildGroupPrompt(reg)
	if !strings.Contains(p, "plugin:cloudflare") || !strings.Contains(p, "expand_tools") || !strings.Contains(p, "call_tool") {
		t.Fatalf("组提示词缺少关键信息: %s", p)
	}
	if BuildGroupPrompt(NewRegistry()) != "" {
		t.Fatalf("无组时不应输出提示段")
	}
	ins := BuildGroupPromptLocalized(reg, i18n.Locale("zh-CN"))
	if !strings.Contains(ins, "plugin:cloudflare") || strings.Contains(ins, `"all"`) || strings.Contains(ins, "core") {
		t.Fatalf("MCP instructions 只应提示插件组，不引导展开 core/all: %s", ins)
	}
	coreOnly := NewRegistry()
	RegisterMetaTools(coreOnly)
	if BuildGroupPromptLocalized(coreOnly, i18n.Locale("zh-CN")) != "" {
		t.Fatalf("只有核心工具时不应生成 expand_tools 提示")
	}
}

// TestToolAliasResolve 旧工具名别名：按旧名直调命中现工具，并补上预设参数；
// 调用方显式传的参数优先于预设值。
func TestToolAliasResolve(t *testing.T) {
	reg := NewRegistry()
	_ = reg.Register(&Tool{
		Name: "dbadmin_query", Description: "数据库只读查询", Owner: "dbadmin",
		Group: "plugin:dbadmin", Category: "db",
		Handler: func(args map[string]any) (string, error) { return `{"ok":true}`, nil },
	})
	reg.RegisterAlias("dbadmin_list_connections", AliasSpec{
		Target: "dbadmin_query", Defaults: map[string]any{"action": "connections"},
	})

	tool, args := reg.Resolve("dbadmin_list_connections", map[string]any{"conn": "local"})
	if tool == nil || tool.Name != "dbadmin_query" {
		t.Fatalf("别名应解析到目标工具: %+v", tool)
	}
	if args["action"] != "connections" || args["conn"] != "local" {
		t.Fatalf("别名参数合并异常: %+v", args)
	}
	if tool, args := reg.Resolve("dbadmin_list_connections", map[string]any{"action": "query"}); args["action"] != "query" {
		t.Fatalf("调用方显式参数应优先: %+v args=%+v", tool, args)
	}

	// 别名不污染工具清单：tools/list 与组内展开都看不到它。
	for _, x := range reg.VisibleTools() {
		if x.Name == "dbadmin_list_connections" {
			t.Fatalf("别名不应出现在 tools/list")
		}
	}
	for _, x := range reg.GroupTools("plugin:dbadmin") {
		if x.Name == "dbadmin_list_connections" {
			t.Fatalf("别名不应出现在 expand_tools 清单")
		}
	}

	// 插件停用后别名随目标工具一起消失。
	reg.UnregisterByOwner("dbadmin")
	if tool, _ := reg.Resolve("dbadmin_list_connections", nil); tool != nil {
		t.Fatalf("目标工具下线后别名应失效")
	}
}

func TestJSONRPCToolsListAndNestedCall(t *testing.T) {
	reg := newTestRegistry()
	srv := NewServer(reg)

	listReq := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	listResp := httptest.NewRecorder()
	srv.Handler()(listResp, listReq)
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listResp.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Result.Tools {
		names[tool.Name] = true
	}
	if names["cloudflare_list_zones"] || !names[ExpandToolsName] || !names[CallToolName] {
		t.Fatalf("tools/list 收纳结果不符: %+v", names)
	}

	body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"cloudflare_list_zones","arguments":{}}}}`
	callReq := httptest.NewRequest("POST", "/mcp", strings.NewReader(body)).WithContext(WithCaller(context.Background(), Caller{Scope: "read"}))
	callResp := httptest.NewRecorder()
	srv.Handler()(callResp, callReq)
	var called struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(callResp.Body.Bytes(), &called); err != nil {
		t.Fatal(err)
	}
	if called.Result.IsError || len(called.Result.Content) == 0 || called.Result.Content[0].Text != `{"zones":[]}` {
		t.Fatalf("嵌套调用结果不符: %s", callResp.Body.String())
	}
}

func TestToolCallCtxAndReplace(t *testing.T) {
	// CallCtx 必须把调用方 ctx 交给 CtxRichHandler；Call 走 Background 兜底。
	reg := NewRegistry()
	_ = reg.Register(&Tool{
		Name: "net_probe", Owner: "demo",
		CtxRichHandler: func(ctx context.Context, args map[string]any) (*ToolResult, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return &ToolResult{Content: []Content{{Type: "text", Text: "ok"}}}, nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reg.Get("net_probe").CallCtx(ctx, nil); err == nil {
		t.Fatal("CallCtx 应把已取消的 ctx 传给 CtxRichHandler")
	}
	if res, err := reg.Get("net_probe").Call(nil); err != nil || res == nil || res.Content[0].Text != "ok" {
		t.Fatalf("Call 应回退 Background: res=%+v err=%v", res, err)
	}

	// Replace 原子替换：冲突时不删除旧工具。
	_ = reg.Register(&Tool{Name: "old_a", Owner: "demo", Handler: func(map[string]any) (string, error) { return "old", nil }})
	_ = reg.Register(&Tool{Name: "taken", Owner: "core", Handler: func(map[string]any) (string, error) { return "taken", nil }})
	if err := reg.Replace([]string{"old_a"}, []*Tool{{Name: "taken", Owner: "demo"}}); err == nil {
		t.Fatal("与组外工具重名应拒绝 Replace")
	}
	if reg.Get("old_a") == nil {
		t.Fatal("Replace 失败时不应删除旧工具")
	}
	if err := reg.Replace([]string{"old_a"}, []*Tool{{Name: "new_a", Owner: "demo"}}); err != nil {
		t.Fatalf("Replace 失败: %v", err)
	}
	if reg.Get("old_a") != nil || reg.Get("new_a") == nil {
		t.Fatal("Replace 应移除旧工具并注册新工具")
	}
}
