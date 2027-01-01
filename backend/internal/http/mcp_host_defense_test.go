package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

func newHostDefenseMCPTest(t *testing.T) (*Server, *mcp.Registry) {
	t.Helper()
	h := newDefenseServer(t)
	s := h.s
	s.MCPReg = mcp.NewRegistry()
	mcp.RegisterMetaTools(s.MCPReg)
	s.registerHostDefenseMCPTools()
	return s, s.MCPReg
}

func hdCall(t *testing.T, reg *mcp.Registry, scope, tool string, args map[string]any) (bool, string) {
	t.Helper()
	srv := mcp.NewServer(reg)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": mcp.CallToolName, "arguments": map[string]any{"name": tool, "arguments": args}},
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
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, rec.Body.String())
	}
	txt := ""
	if len(resp.Result.Content) > 0 {
		txt = resp.Result.Content[0].Text
	}
	return resp.Result.IsError, txt
}

func TestHostDefenseMCPGroupRegistrationAndPrompt(t *testing.T) {
	_, reg := newHostDefenseMCPTest(t)
	tools := reg.GroupTools(hostDefenseMCPGroup)
	if len(tools) != 19 {
		t.Fatalf("期望 19 个主机防御工具，实际 %d", len(tools))
	}
	foundGroup := false
	for _, g := range reg.GroupsLocalized(i18n.LastSeen()) {
		if g.Key == hostDefenseMCPGroup {
			foundGroup = g.ToolCount == 19 && g.Label == "主机防御"
		}
	}
	if !foundGroup {
		t.Fatalf("host_defense 收纳组未正确出现在组提示列表: %+v", reg.GroupsLocalized(i18n.LastSeen()))
	}
	ins := mcp.BuildGroupPromptLocalized(reg, i18n.Locale("zh-CN"))
	if !strings.Contains(ins, "host_defense") {
		t.Fatalf("内置 Agent 组提示词未包含 host_defense: %s", ins)
	}
	for _, tool := range tools {
		if tool.Legacy || tool.Description == "" || tool.InputSchema == nil {
			t.Fatalf("组工具异常: %s", tool.Name)
		}
		if v, ok := i18n.Lookup(i18n.Locale("en-US"), "mcp.tool."+tool.Name+".description"); !ok || v == "" {
			t.Fatalf("缺少英文描述覆盖: %s", tool.Name)
		}
	}
	raw, err := reg.Get(mcp.ExpandToolsName).Handler(map[string]any{"group": hostDefenseMCPGroup})
	if err != nil || len(raw) > 60000 {
		t.Fatalf("expand_tools(host_defense) 失败或超长: err=%v len=%d", err, len(raw))
	}
}

func TestHostDefenseMCPPolicyVersionAndReviewFlow(t *testing.T) {
	s, reg := newHostDefenseMCPTest(t)
	for _, id := range []uint{1, 2} {
		if err := s.db.Create(&model.SshHost{ID: id, OS: "linux", Group: "web"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	isErr, text := hdCall(t, reg, "read", "host_defense_policy_get", map[string]any{"scope": "group", "hostId": 1, "history": true})
	if isErr || !strings.Contains(text, "group:web") || !strings.Contains(text, `"version":0`) {
		t.Fatalf("分组策略读取失败: isErr=%v %s", isErr, text)
	}

	isErr, text = hdCall(t, reg, "read", "host_defense_policy_save", map[string]any{
		"hostId": 1, "scope": "group", "version": 0, "policy": map[string]any{},
	})
	if !isErr || !strings.Contains(text, "read") {
		t.Fatalf("read Key 调策略保存应被拦截: %v %s", isErr, text)
	}

	isErr, text = hdCall(t, reg, "write", "host_defense_policy_save", map[string]any{
		"hostId": 1, "scope": "group", "policy": map[string]any{},
	})
	if !isErr || !strings.Contains(text, "version 必填") {
		t.Fatalf("缺 version 必须拒绝而非盲写: %v %s", isErr, text)
	}

	pol := s.Agent.GetDefensePolicy()
	pol.SSH.WindowSecs = 10
	isErr, text = hdCall(t, reg, "write", "host_defense_policy_save", map[string]any{
		"hostId": 1, "scope": "group", "version": 0, "policy": pol,
	})
	if !isErr || !strings.Contains(text, "SSH") {
		t.Fatalf("过低 SSH 阈值必须在工具层拦截: %v %s", isErr, text)
	}

	pol = s.Agent.GetDefensePolicy()
	pol.SSH.AutoBan = false
	isErr, text = hdCall(t, reg, "write", "host_defense_policy_save", map[string]any{
		"hostId": 1, "scope": "group", "version": 0, "scopeKey": "group:web", "policy": pol,
	})
	if isErr || !strings.Contains(text, `"ok":true`) {
		t.Fatalf("合法策略保存失败: %v %s", isErr, text)
	}
	isErr, _ = hdCall(t, reg, "write", "host_defense_policy_save", map[string]any{
		"hostId": 1, "scope": "group", "version": 0, "scopeKey": "group:web", "policy": pol,
	})
	if !isErr {
		t.Fatal("旧 version 重复提交必须触发乐观锁冲突")
	}

	ev := model.DefenseEvent{HostID: 1, UID: "test-ev-1", Kind: "ssh_fail", Severity: "warn", State: "open", IP: "192.0.2.9"}
	if err := s.db.Create(&ev).Error; err != nil {
		t.Fatal(err)
	}
	if isErr, txt := hdCall(t, reg, "read", "host_defense_event_review", map[string]any{"hostId": 1, "eventId": ev.ID, "state": "resolved"}); !isErr {
		t.Fatalf("read Key 复核事件应被拒绝，实际未拒绝: %s", txt)
	}
	isErr, text = hdCall(t, reg, "write", "host_defense_event_review", map[string]any{"hostId": 1, "eventId": ev.ID, "state": "false_positive", "note": "误报核对"})
	if isErr {
		t.Fatalf("write Key 复核事件失败: %s", text)
	}
	var got model.DefenseEvent
	s.db.First(&got, ev.ID)
	if got.State != "false_positive" {
		t.Fatalf("事件状态未更新为 false_positive: %s", got.State)
	}

	isErr, text = hdCall(t, reg, "write", "host_defense_ban", map[string]any{"hostId": 1, "ip": "evil.example.com"})
	if !isErr || !strings.Contains(text, "IP") {
		t.Fatalf("非法封禁目标必须在工具层拦截: %v %s", isErr, text)
	}
}

func TestHostDefenseMCPDestructiveRemediateGates(t *testing.T) {
	s, reg := newHostDefenseMCPTest(t)
	_ = s
	if isErr, txt := hdCall(t, reg, "write", "host_defense_remediate", map[string]any{"hostId": 1, "action": "quarantine"}); !isErr || !strings.Contains(txt, "write") {
		t.Fatalf("write Key 调 Destructive 处置应被拒: %v %s", isErr, txt)
	}
	srv := mcp.NewServer(reg)
	srv.SetAllowDestructive(func() bool { return false })
	callAdmin := func() (bool, string) {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": mcp.CallToolName, "arguments": map[string]any{"name": "host_defense_remediate", "arguments": map[string]any{"hostId": 1, "action": "bad"}}},
		})
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(payload))).WithContext(mcp.WithCaller(context.Background(), mcp.Caller{Scope: "admin"}))
		rec := httptest.NewRecorder()
		srv.Handler()(rec, req)
		var resp struct {
			Result struct {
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
		return false, txt
	}
	if _, txt := callAdmin(); !strings.Contains(txt, "危险") {
		t.Fatalf("admin 未开自动危险动作应被拦截: %s", txt)
	}
	srv.SetAllowDestructive(func() bool { return true })
	if _, txt := callAdmin(); !strings.Contains(txt, "action 只能是") {
		t.Fatalf("开启自动危险动作后应进入真实业务校验并返回参数错误: %s", txt)
	}
}

func TestHostDefenseMCPProductionRegistryNonLegacy(t *testing.T) {
	reg := mcpExposureRegistry(t)
	tools := reg.GroupTools(hostDefenseMCPGroup)
	if len(tools) != 19 {
		t.Fatalf("完整装配后 host_defense 组工具数不符: %d", len(tools))
	}
	for _, grp := range []string{hostDefenseMCPGroup, wafMCPGroup} {
		for _, gt := range reg.GroupTools(grp) {
			if gt.Handler == nil && gt.CtxHandler == nil && gt.RichHandler == nil {
				t.Fatalf("组工具缺少执行器 Handler: %s", gt.Name)
			}
		}
	}
	for _, tool := range tools {
		if tool.Legacy {
			t.Fatalf("host_defense 组工具被误标 Legacy: %s", tool.Name)
		}
		if _, _, err := mcp.ResolveNested(reg, map[string]any{"name": tool.Name, "arguments": map[string]any{}}); err != nil {
			t.Fatalf("ResolveNested 失败: %s %v", tool.Name, err)
		}
	}
}
