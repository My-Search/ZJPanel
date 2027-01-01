package opsagent

import (
	"context"
	"strings"
	"testing"

	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

func TestStandaloneDestructiveToolGates(t *testing.T) {
	called := false
	tool := &mcp.Tool{
		Name: "test_standalone_destructive", Mutating: true, Destructive: true,
		Handler: func(map[string]any) (string, error) { called = true; return "ok", nil },
	}
	spec, ok := tool.ActionSpecFor("")
	if !ok || !spec.Destructive || !spec.Mutating || spec.Scope != "admin" {
		t.Fatalf("独立危险工具的 ActionSpec 应为 Destructive + admin: %+v ok=%v", spec, ok)
	}
	if tool.IsReadOnly() || !tool.HasDestructive() {
		t.Fatal("IsReadOnly/HasDestructive 标记不正确")
	}
	at := agentToolOf(tool)
	if !needsConfirm(ModeConfirm, at, "") || needsConfirm(ModeAuto, at, "") {
		t.Fatal("ModeConfirm 应挂起确认，ModeAuto 不弹交互确认")
	}
	s := &Service{}
	out := s.executePanelTool(context.Background(), &model.OpsAgentSession{DefenseMode: ModeObserve}, tool, nil, "")
	if called || !strings.Contains(out.Text, "仅观察") {
		t.Fatalf("ModeObserve 应拦截且不执行处理器: called=%v out=%s", called, out.Text)
	}
}
