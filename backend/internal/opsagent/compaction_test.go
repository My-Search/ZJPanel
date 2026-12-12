package opsagent

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

func TestEstimateTextTokens(t *testing.T) {
	cn := estimateTextTokens("检查主机安全状态")         // 8 个非 ASCII → 8+1（非空下限）= 9
	en := estimateTextTokens("check disk usage") // 17 ASCII → 17/4+1 = 5
	if cn != 9 {
		t.Errorf("中文估算=%d 期望 9", cn)
	}
	if en != 5 {
		t.Errorf("英文估算=%d 期望 5", en)
	}
	if estimateTextTokens("") != 0 {
		t.Error("空文本应为 0")
	}
}

func TestPickCompactBoundary(t *testing.T) {
	for _, role := range []string{"user", "event"} {
		t.Run(role, func(t *testing.T) {
			rows := []model.OpsAgentMessage{
				{Role: "user", Content: strings.Repeat("早", 20000)},
				{Role: "assistant", Content: "已结束上一轮"},
				{Role: role, Content: "只检查，不修改"},
				{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "list_sites", "{}")})},
				{Role: "tool", Meta: metaToolJSON("c1"), Content: "站点在线"},
			}
			if got := pickCompactBoundary(rows); got != 2 {
				t.Fatalf("希望从最近的 %s 消息起完整保留本轮，实际切点 %d", role, got)
			}
			if got := pickCompactBoundary(rows[:2]); got != 0 {
				t.Fatalf("不足 4 行不能压缩，实际切点 %d", got)
			}
		})
	}
}

// 一个用户回合也应能推进压缩。机械地只留三行会切进并行工具批次，
// 必须回退到声明这三个调用的 assistant，而不是留下孤立的第二、三个结果。
func TestPickCompactBoundaryToolBatchCut(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "排查站点"},
		{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "list_sites", "{}")})},
		{Role: "tool", Meta: metaToolJSON("c1"), Content: strings.Repeat("站", 2000)},
		{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{
			llmCall("c2", "status", "{}"), llmCall("c3", "logs", "{}"), llmCall("c4", "metrics", "{}"),
		})},
		{Role: "tool", Meta: metaToolJSON("c2"), Content: "状态"},
		{Role: "tool", Meta: metaToolJSON("c3"), Content: "日志"},
		{Role: "tool", Meta: metaToolJSON("c4"), Content: "指标"},
	}
	if b := pickCompactBoundary(rows); b != 3 {
		t.Fatalf("单轮内应压缩第一个已完成批次，完整保留后三个工具结果及其声明，实际切点 %d", b)
	}
}

func TestPickCompactBoundarySummaryAloneDoesNotTrigger(t *testing.T) {
	mk := func(role, content string) model.OpsAgentMessage {
		return model.OpsAgentMessage{Role: role, Content: content}
	}
	rows := []model.OpsAgentMessage{
		mk("summary", strings.Repeat("旧", 3000)),
		mk("assistant", "短回复"),
		mk("tool", "小结果"),
		mk("assistant", "短回复"),
		mk("tool", "小结果"),
		mk("assistant", "最终回答"),
	}
	if b := pickCompactBoundary(rows); b != 0 {
		t.Fatalf("只有摘要自身价值时不应再次压缩，得到切点 %d", b)
	}
}
func TestBuildContextSkipsSummarizedRange(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}
	sess := model.OpsAgentSession{Title: "t", DefenseMode: "observe"}
	db.Create(&sess)
	db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: "第一条（将被压缩）"}) // id=1
	db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant", Content: "好的"})   // id=2
	db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "summary", Content: "摘要：用户问过 X",
		Meta: `{"toId":2,"count":2,"continuous":true}`}) // id=3
	db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: "最新问题"}) // id=4

	msgs := s.buildContext(&sess, nil, nil)
	// system + 摘要(system) + 最新问题 = 3；id 1/2 被跳过
	if len(msgs) != 3 {
		t.Fatalf("消息数应 3，实际 %d: %+v", len(msgs), msgs)
	}
	if msgs[1].Role != "system" || !strings.Contains(msgs[1].Content, "2 条") || !strings.Contains(msgs[1].Content, "用户问过 X") {
		t.Fatalf("摘要行渲染错误: %+v", msgs[1])
	}
	if msgs[2].Content != "最新问题" {
		t.Fatalf("范围外的最新消息应保留: %+v", msgs[2])
	}
	// 原始行仍在库中（绝不删除）
	var cnt int64
	db.Model(&model.OpsAgentMessage{}).Where("session_id = ? AND role <> 'summary'", sess.ID).Count(&cnt)
	if cnt != 3 {
		t.Fatalf("原始消息应保留 3 条（含摘要外全部），实际 %d", cnt)
	}
}
