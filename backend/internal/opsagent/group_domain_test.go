package opsagent

import (
	"context"
	"strings"
	"testing"

	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

func TestGroupedDomainToolHiddenFromTableButCallableAndGated(t *testing.T) {
	reg := mcp.NewRegistry()
	readCalls, writeCalls := 0, 0
	if err := reg.Register(&mcp.Tool{
		Name: "site_admin", Owner: "core", Group: "site", GroupLabel: "网站运维", GroupSummary: "站点域",
		Actions: map[string]mcp.ActionSpec{
			"list":   {Mutating: false, Scope: "read"},
			"delete": {Mutating: true, Scope: "write"},
		},
		Handler: func(args map[string]any) (string, error) {
			if args["action"] == "list" {
				readCalls++
				return `{"ok":true}`, nil
			}
			writeCalls++
			return `{"ok":true}`, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Register(&mcp.Tool{Name: mcp.ExpandToolsName, Handler: func(map[string]any) (string, error) { return `{}`, nil }})
	_ = reg.Register(&mcp.Tool{Name: mcp.CallToolName, Nested: &mcp.NestedSpec{NameArg: "name", ArgsArg: "arguments"}, Handler: func(map[string]any) (string, error) { return "", nil }})

	s := &Service{db: testDB(t), reg: reg}
	for _, mode := range []string{ModeObserve, ModeConfirm, ModeAuto} {
		for _, tool := range s.buildToolset(mode, true, false) {
			if tool.Name == "site_admin" {
				t.Fatalf("收纳组工具不应出现在 %s 初始工具表", mode)
			}
		}
	}

	sess := &model.OpsAgentSession{DefenseMode: ModeObserve}
	got := s.dispatchRich(context.Background(), sess, llmCall("1", "site_admin", `{"action":"list"}`))
	if readCalls != 1 || !strings.Contains(got.Text, `"ok":true`) {
		t.Fatalf("收纳组只读工具直调失败: readCalls=%d text=%s", readCalls, got.Text)
	}
	_ = s.dispatchRich(context.Background(), sess, llmCall("2", "site_admin", `{"action":"delete"}`))
	if writeCalls != 0 {
		t.Fatal("ModeObserve 下直调收纳组写动作必须被二次门控拦截")
	}
	_ = s.dispatchRich(context.Background(), sess, llmCall("3", mcp.CallToolName, `{"name":"site_admin","arguments":{"action":"list"}}`))
	if readCalls != 2 {
		t.Fatalf("call_tool 调用收纳组工具失败: readCalls=%d", readCalls)
	}
	if !s.subAgentToolAllowed(SubAgentExplore, "expand_tools") || !s.subAgentToolAllowed(SubAgentExplore, "call_tool") || !s.subAgentToolAllowed(SubAgentExplore, "site_admin") {
		t.Fatal("子代理应保留 expand_tools/call_tool 入口与只读域工具访问")
	}
}
