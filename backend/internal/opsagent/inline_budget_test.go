package opsagent

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/llm"
)

// 单条消息超窗时压缩永远救不回来（最新一条不可压），必须按窗口预算截断请求视图。
func TestClampInlinedContent(t *testing.T) {
	s := &Service{db: testDB(t)}
	if err := s.SaveLLM("http://example.invalid", "", "test-model", 9000, nil, ""); err != nil {
		t.Fatalf("保存模型配置失败: %v", err)
	}
	if got := s.inlineMessageBudget(); got != 3000 {
		t.Fatalf("单条消息预算=%d，期望 3000（窗口 9000 的 1/3）", got)
	}

	long := strings.Repeat("早", 6000) // 约 6000 tokens，远超 3000
	got := s.clampInlinedContent(long)
	if estimateTextTokens(got) > 3000+80 {
		t.Fatalf("截断后仍超出单条预算: %d", estimateTextTokens(got))
	}
	if !strings.Contains(got, "已截断") {
		t.Fatalf("截断必须明确告知: %q", got[len(got)-80:])
	}

	short := "检查磁盘"
	if got := s.clampInlinedContent(short); got != short {
		t.Fatalf("预算内的消息不应被改动: %q", got)
	}
}

func TestTruncateTextToTokens(t *testing.T) {
	if got := truncateTextToTokens("abcdef", 1); got != "abcd" {
		t.Fatalf("ASCII 1 token 应保留 4 字符，实际 %q", got)
	}
	if got := truncateTextToTokens("中文中文", 2); got != "中文" {
		t.Fatalf("CJK 1 字符=1 token，实际 %q", got)
	}
	if got := truncateTextToTokens("中文", 0); got != "" {
		t.Fatalf("预算 0 应为空，实际 %q", got)
	}
}

// 工具表体积能到几万 token，估算必须计入，否则压缩触发得太晚。
func TestEstimateToolsTokens(t *testing.T) {
	if got := estimateToolsTokens(nil); got != 0 {
		t.Fatalf("空工具表应为 0，实际 %d", got)
	}
	tools := []llm.Tool{{
		Name: "host_exec", Description: strings.Repeat("执行命令", 20),
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"command": map[string]any{"type": "string", "description": strings.Repeat("命令", 20)},
		}},
	}}
	if got := estimateToolsTokens(tools); got < 100 {
		t.Fatalf("工具表估算过小: %d", got)
	}
}
