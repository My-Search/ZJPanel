package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

func newWafMCPTestServer(t *testing.T) (*Server, *mcp.Registry) {
	t.Helper()
	dir := t.TempDir()
	cfg := &pkg.Config{DataDir: dir, NginxPrefix: dir}
	m, err := edgewaf.New(cfg, nginx.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	s := &Server{MCPReg: mcp.NewRegistry(), EdgeWAF: m}
	mcp.RegisterMetaTools(s.MCPReg)
	s.registerWafMCPTools()
	return s, s.MCPReg
}

func callWafMCPTool(t *testing.T, reg *mcp.Registry, caller mcp.Caller, toolName string, args map[string]any) (bool, bool, string) {
	t.Helper()
	srv := mcp.NewServer(reg)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": mcp.CallToolName, "arguments": map[string]any{"name": toolName, "arguments": args}},
	})
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(payload))).WithContext(mcp.WithCaller(context.Background(), caller))
	rec := httptest.NewRecorder()
	srv.Handler()(rec, req)
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析 MCP 响应失败: %v body=%s", err, rec.Body.String())
	}
	text := ""
	if len(resp.Result.Content) > 0 {
		text = resp.Result.Content[0].Text
	}
	return resp.Result.IsError, strings.Contains(text, "危险") || strings.Contains(text, "作用域"), text
}

func TestWafMCPToolGroupRegistrationAndExpansion(t *testing.T) {
	s, reg := newWafMCPTestServer(t)
	_ = s

	groups := reg.Groups()
	found := false
	for _, g := range groups {
		if g.Key == wafMCPGroup {
			found = true
			if g.Label == "" || g.Summary == "" || g.ToolCount < 20 {
				t.Fatalf("waf 组元数据不完整: %+v", g)
			}
		}
	}
	if !found {
		t.Fatalf("收纳组 %s 未出现在 Groups 列表: %+v", wafMCPGroup, groups)
	}
	for _, tool := range reg.VisibleTools() {
		if tool.Group == wafMCPGroup {
			t.Fatalf("waf 组工具不应出现在默认 tools/list: %s", tool.Name)
		}
	}
	for _, tool := range reg.GroupTools(wafMCPGroup) {
		if tool.Description == "" || tool.InputSchema == nil || tool.Legacy {
			t.Fatalf("waf 组工具缺少描述/schema 或误标 Legacy: %s", tool.Name)
		}
	}

	raw, err := reg.Get(mcp.ExpandToolsName).Handler(map[string]any{"group": wafMCPGroup})
	if err != nil {
		t.Fatal(err)
	}
	var expanded struct {
		OK    bool `json:"ok"`
		Count int  `json:"toolCount"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(raw), &expanded); err != nil || !expanded.OK || expanded.Count != len(reg.GroupTools(wafMCPGroup)) {
		t.Fatalf("expand_tools(waf) 结果异常: err=%v count=%d", err, expanded.Count)
	}
	if len(raw) > 60000 {
		t.Fatalf("展开结果过大（%d 字节），可能被 Agent 64000 上限截断", len(raw))
	}
}

func TestWafMCPReadToolsViaNestedCall(t *testing.T) {
	_, reg := newWafMCPTestServer(t)
	isErr, _, text := callWafMCPTool(t, reg, mcp.Caller{Scope: "read"}, "waf_builtin_rules", map[string]any{})
	if isErr || !strings.Contains(text, "910200") || !strings.Contains(text, "sqli") {
		t.Fatalf("waf_builtin_rules 嵌套调用失败: isErr=%v %s", isErr, text)
	}
	isErr, _, text = callWafMCPTool(t, reg, mcp.Caller{Scope: "read"}, "waf_overview", map[string]any{})
	if isErr || !strings.Contains(text, `"revision"`) {
		t.Fatalf("waf_overview 只读调用失败: %s", text)
	}
	isErr, _, text = callWafMCPTool(t, reg, mcp.Caller{Scope: "read"}, "waf_simulate", map[string]any{
		"site": "a.example.org", "uri": "/index.php?id=1%27%20OR%201=1--",
		"profilePatch": map[string]any{"mode": "block"},
	})
	if isErr || (!strings.Contains(text, "910200") && !strings.Contains(text, "wouldDeny")) {
		t.Fatalf("waf_simulate 未识别 SQLi 样本: isErr=%v %s", isErr, text)
	}
}

func TestWafMCPPermissionGatesForWriteAndDestructive(t *testing.T) {
	_, reg := newWafMCPTestServer(t)

	isErr, _, text := callWafMCPTool(t, reg, mcp.Caller{Scope: "read"}, "waf_rule_modes_set", map[string]any{
		"modes": map[string]any{"910200": "observe"},
	})
	if !isErr || !strings.Contains(text, "read") {
		t.Fatalf("read Key 调用写工具应被拒绝: isErr=%v %s", isErr, text)
	}

	isErr, _, _ = callWafMCPTool(t, reg, mcp.Caller{Scope: "write"}, "waf_version_restore", map[string]any{"revision": 9999})
	if !isErr {
		t.Fatal("write Key 调用 Destructive 工具必须被拒绝")
	}

	srv := mcp.NewServer(reg)
	srv.SetAllowDestructive(func() bool { return false })
	callWithSrv := func(scope string, args map[string]any) (bool, string) {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": mcp.CallToolName, "arguments": map[string]any{"name": "waf_version_restore", "arguments": args}},
		})
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(payload))).WithContext(mcp.WithCaller(context.Background(), mcp.Caller{Scope: scope}))
		rec := httptest.NewRecorder()
		srv.Handler()(rec, req)
		var resp struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		txt := ""
		if len(resp.Result.Content) > 0 {
			txt = resp.Result.Content[0].Text
		}
		return resp.Result.IsError, txt
	}
	if isErr, txt := callWithSrv("admin", map[string]any{"revision": 9999}); !isErr || !strings.Contains(txt, "危险") {
		t.Fatalf("未开启自动危险动作时 admin 也应拦截 Destructive: %v %s", isErr, txt)
	}
	srv.SetAllowDestructive(func() bool { return true })
	if isErr, txt := callWithSrv("admin", map[string]any{"revision": 9999}); !isErr || strings.Contains(txt, "危险") {
		t.Fatalf("开启自动危险动作后应放行门控进入业务逻辑（版本不存在报错而非权限拒绝）: %v %s", isErr, txt)
	}
}

func TestMutateEdgeConfigRetriesStaleWithoutMutatingOriginal(t *testing.T) {
	original := edgewaf.Defaults()
	original.Default = "standard"
	rev := uint(10)
	publishCalls := 0
	fetch := func() (uint, edgewaf.Config, error) { return rev, original, nil }
	publish := func(expected uint, next edgewaf.Config) (uint, error) {
		publishCalls++
		if expected != rev {
			return 0, edgewaf.ErrStale
		}
		if publishCalls == 1 {
			rev = 11
			sp := original.Profiles["standard"]
			sp.BodyKB = 512
			original.Profiles["standard"] = sp
			return 0, edgewaf.ErrStale
		}
		return rev + 1, nil
	}
	id, err := mutateEdgeConfig(fetch, publish, func(c *edgewaf.Config) error {
		_, err := edgewaf.PatchProfile(c, edgewaf.ProfileTarget{Site: "a.example.com"}, map[string]any{"bodyLimitMode": "block"})
		return err
	})
	if err != nil || id != 12 || publishCalls != 2 {
		t.Fatalf("乐观锁冲突重试失败: id=%d calls=%d err=%v", id, publishCalls, err)
	}
	if _, ok := original.Sites["a.example.com"]; ok || original.Profiles["standard"].BodyLimitMode == "block" {
		t.Fatal("局部修改不得污染 fetch 返回的原配置对象")
	}
	invalidCalls := 0
	_, err = mutateEdgeConfig(fetch, func(uint, edgewaf.Config) (uint, error) { invalidCalls++; return 99, nil }, func(c *edgewaf.Config) error {
		_, err := edgewaf.PatchProfile(c, edgewaf.ProfileTarget{}, map[string]any{"bodyLimitMode": "invalid-mode"})
		return err
	})
	if err == nil || invalidCalls != 0 {
		t.Fatalf("非法配置必须在 Publish 前拦截: err=%v publishCalls=%d", err, invalidCalls)
	}
}

func TestWafMCPToolsSurviveFullRegistrationAsNonLegacyGroup(t *testing.T) {
	reg := mcpExposureRegistry(t)
	tools := reg.GroupTools(wafMCPGroup)
	if len(tools) < 25 {
		t.Fatalf("完整装配后 waf 组工具数量不足: %d", len(tools))
	}
	for _, tool := range tools {
		if tool.Legacy {
			t.Fatalf("waf 组工具不能被标 Legacy: %s", tool.Name)
		}
		resolved, _, err := mcp.ResolveNested(reg, map[string]any{"name": tool.Name, "arguments": map[string]any{}})
		if err != nil || resolved == nil || resolved.Name != tool.Name {
			t.Fatalf("call_tool 解析 waf 组工具失败: %s err=%v", tool.Name, err)
		}
	}
	spec, _ := reg.Get("waf_version_restore").ActionSpecFor("")
	if !spec.Destructive || spec.Scope != "admin" {
		t.Fatalf("waf_version_restore 应为 admin 危险动作: %+v", spec)
	}
	spec2, _ := reg.Get("waf_profile_patch").ActionSpecFor("")
	if !spec2.Mutating || spec2.Destructive || spec2.Scope != "write" {
		t.Fatalf("waf_profile_patch 应为普通 write 工具: %+v", spec2)
	}
}
