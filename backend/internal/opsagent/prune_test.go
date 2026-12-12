package opsagent

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

func cjk(n int) string { return strings.Repeat("工", n) }

// 最近一轮整体不动；保护线之外的旧工具输出才会被裁。
func TestPruneProtectsRecentTurnAndLine(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "旧请求"},
		{Role: "tool", ToolName: "host_exec", Content: cjk(4000)},
		{Role: "tool", ToolName: "host_exec", Content: cjk(3000)},
		{Role: "user", Content: "最新请求"},
		{Role: "tool", ToolName: "host_exec", Content: cjk(500)},
	}
	out, res := pruneToolOutputs(rows, 10_000) // 保护线 5000，最小收益 1000
	if res.count != 1 {
		t.Fatalf("应只裁越过保护线的那一条，实际 %d（freed=%d）", res.count, res.freedTokens)
	}
	// 保护线按「从新往旧累计」计算：更新的 3000 在保护线内，更旧的 4000 越线被裁。
	if out[1].Content != toolPrunePlaceholder {
		t.Fatalf("越过保护线的旧输出应被裁: %q", out[1].Content)
	}
	if out[2].Content != rows[2].Content {
		t.Fatal("保护线内的输出不应被裁")
	}
	if out[4].Content != rows[4].Content {
		t.Fatal("最新一轮的输出不应被裁")
	}
	// 可逆：原始切片一条都不改（库里原文保持不变）。
	if rows[1].Content != cjk(4000) {
		t.Fatal("裁剪必须只作用于返回的视图，不能改写原切片")
	}
	if len(out) != len(rows) {
		t.Fatal("裁剪不得增删消息（工具声明/结果配对不能被破坏）")
	}
	for i := range out {
		if out[i].Role != rows[i].Role {
			t.Fatalf("第 %d 行的角色被改动: %s", i, out[i].Role)
		}
	}
}

// 白名单工具（记忆/知识库/提问/子代理回执）的输出永不裁剪。
func TestPruneSkipsProtectedTools(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "旧请求"},
		{Role: "tool", ToolName: "host_exec", Content: cjk(3000)},
		{Role: "tool", ToolName: "host_exec", Content: cjk(3000)},
		{Role: "tool", ToolName: "memory_search", Content: cjk(4000)},
		{Role: "user", Content: "最新请求"},
	}
	out, res := pruneToolOutputs(rows, 10_000)
	if res.count == 0 {
		t.Fatal("越过保护线的命令输出应被裁")
	}
	if out[3].Content != rows[3].Content {
		t.Fatal("白名单工具输出不应被裁")
	}
	if out[1].Content != toolPrunePlaceholder {
		t.Fatal("普通工具输出应被裁")
	}
}

// 白名单之外，重要性低的先裁：释放量够时不动 read_file 这类证据型输出。
func TestPruneKeepsHighImportanceWhenLowIsEnough(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "旧请求"},
		{Role: "tool", ToolName: "host_exec", Content: cjk(4000)},
		{Role: "tool", ToolName: "read_file", Content: cjk(4000)},
		{Role: "user", Content: "最新请求"},
	}
	out, res := pruneToolOutputs(rows, 10_000)
	if res.count != 1 {
		t.Fatalf("低重要性输出已够最小收益，应该只裁一条，实际 %d", res.count)
	}
	if out[1].Content != toolPrunePlaceholder {
		t.Fatal("命令回显应先被裁")
	}
	if out[2].Content != rows[2].Content {
		t.Fatal("read_file 的结果包含关键证据，低重要性够用时不应裁")
	}
}

// 低重要性释放量不足最小收益时，才轮到高重要性输出，且先裁小的。
func TestPruneFallsBackToHighImportanceSmallestFirst(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "旧请求"},
		{Role: "tool", ToolName: "read_file", Content: cjk(4000)},
		{Role: "tool", ToolName: "read_file", Content: cjk(500)},
		{Role: "tool", ToolName: "host_exec", Content: cjk(500)},
		{Role: "tool", ToolName: "host_exec", Content: cjk(4600)},
		{Role: "user", Content: "最新请求"},
	}
	// 保护线 5000：最新 4600 在保护线内；500 的命令输出越线（候选 500 < 1000），
	// 再补最小的 read_file(500) 才够最小收益；大的 read_file(4000) 保留。
	out, res := pruneToolOutputs(rows, 10_000)
	if res.count != 2 {
		t.Fatalf("应为 1 条低重要性 + 1 条最小的高重要性，实际 %d 条", res.count)
	}
	if out[3].Content != toolPrunePlaceholder || out[2].Content != toolPrunePlaceholder {
		t.Fatal("越过保护线的命令输出与最小的 read_file 应被裁")
	}
	if out[1].Content != rows[1].Content {
		t.Fatal("较大的 read_file 不应被裁")
	}
}

// 释放量不足最小收益时整次放弃：不为几 KB 大动干戈。
func TestPruneSkipsWhenGainTooSmall(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "旧请求"},
		{Role: "tool", ToolName: "host_exec", Content: cjk(200)},
		{Role: "tool", ToolName: "host_exec", Content: cjk(4999)}, // 恰好占满保护线（5000）
		{Role: "user", Content: "最新请求"},
	}
	out, res := pruneToolOutputs(rows, 10_000)
	if res.count != 0 || res.freedTokens != 0 {
		t.Fatalf("收益不足时应放弃，实际 %+v", res)
	}
	if out[1].Content != rows[1].Content {
		t.Fatal("放弃裁剪时内容不应变化")
	}
}

// 启用门槛：占用达到触发阈值的 90% 才裁。
func TestShouldPruneGatesAtNinetyPercent(t *testing.T) {
	// limit=10k → 阈值 min(7k, 8.75k) = 7k；90% = 6.3k tokens。
	if shouldPrune([]model.OpsAgentMessage{{Role: "user", Content: cjk(5000)}}, 10_000) {
		t.Fatal("占用远低于阈值时不应启用 Prune")
	}
	if !shouldPrune([]model.OpsAgentMessage{{Role: "user", Content: cjk(6400)}}, 10_000) {
		t.Fatal("占用越过 90% 阈值时应启用 Prune")
	}
	if shouldPrune([]model.OpsAgentMessage{{Role: "user", Content: cjk(6400)}}, 0) {
		t.Fatal("未配置窗口时不应启用 Prune")
	}
}

// 请求视图会裁剪旧工具输出，但库里的行与调用方的切片都不变（可逆）。
func TestBuildContextPrunesViewWithoutTouchingRows(t *testing.T) {
	s := &Service{db: testDB(t)}
	if err := s.SaveLLM("http://127.0.0.1:1", "", "m", 10_000, nil, ""); err != nil {
		t.Fatal(err)
	}
	sess := model.OpsAgentSession{Title: "t", DefenseMode: "observe"}
	if err := s.db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	content := cjk(6500) // 越过 90% 门槛（阈值 7000），也越过保护线
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "看看旧日志"},
		{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "host_exec", "{}")})},
		{Role: "tool", ToolName: "host_exec", Meta: metaToolJSON("c1"), Content: content},
		{Role: "user", Content: "继续"},
	}
	msgs := s.buildContextFromRows(&sess, nil, nil, rows)
	var tool *llm.Message
	for i := range msgs {
		if msgs[i].Role == "tool" {
			tool = &msgs[i]
		}
	}
	if tool == nil || tool.Content != toolPrunePlaceholder {
		t.Fatalf("请求视图应裁剪旧工具输出，实际 %+v", tool)
	}
	if rows[2].Content != content {
		t.Fatal("调用方的行切片不能被改写（库里原文不变）")
	}
}

// 占位符不会被重复计入（第二次压缩不会把占位符当成可释放内容）。
func TestPruneIgnoresExistingPlaceholder(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "旧请求"},
		{Role: "tool", ToolName: "host_exec", Content: cjk(4000)},
		{Role: "tool", ToolName: "host_exec", Content: toolPrunePlaceholder},
		{Role: "tool", ToolName: "host_exec", Content: cjk(4000)},
		{Role: "user", Content: "最新请求"},
	}
	_, res := pruneToolOutputs(rows, 10_000)
	// 保护线 5000：最新一条 4000 落在保护区内，更旧的那条 4000 越线成为候选。
	if res.count != 1 {
		t.Fatalf("已裁剪的占位符不应再次成为候选，实际裁了 %d 条", res.count)
	}
}
