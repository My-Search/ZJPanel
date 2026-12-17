package opsagent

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

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 既有摘要后面跟大批量工具结果时，尾部预算会把切点压到 1（只剩旧摘要一行）。
// 那个切点不能用来摘要，否则新摘要 toId 指向摘要行，窗口会塌缩成只剩摘要。
func TestPlanSummaryNeverCutsRightAfterExistingSummary(t *testing.T) {
	s := &Service{db: testDB(t)}
	const callsN = 50
	calls := make([]llm.ToolCall, callsN)
	for i := range calls {
		calls[i] = llmCall(fmt.Sprintf("c%d", i), "read_file", `{"path":"/x"}`)
	}
	rows := make([]model.OpsAgentMessage, 0, 412)
	rows = append(rows, model.OpsAgentMessage{ID: 1, Role: "summary", Content: strings.Repeat("旧摘要", 800)})
	rows = append(rows, model.OpsAgentMessage{ID: 2, Role: "assistant", Meta: metaToolCallsJSON(calls)})
	body := strings.Repeat("量", 2300)
	for i := 0; i < callsN; i++ {
		rows = append(rows, model.OpsAgentMessage{ID: uint(3 + i), Role: "tool", ToolName: "read_file", Meta: metaToolJSON(fmt.Sprintf("c%d", i)), Content: fmt.Sprintf("out%d %s", i, body)})
	}
	for i := 0; i < 360; i++ {
		rows = append(rows, model.OpsAgentMessage{ID: uint(100 + i), Role: "user", Content: fmt.Sprintf("后续 %d 消息内容填充一点点文本", i)})
	}
	if got := s.tailBoundary(rows); got != 3 {
		t.Fatalf("前置条件：尾部预算切点应落在工具批次内部（3），实际 %d", got)
	}
	for _, minWorth := range []int{0, compactionMinWorthTokens} {
		plan, ok := s.planSummary(rows, minWorth)
		if !ok {
			t.Fatalf("minWorth=%d 应能找到可压缩前缀", minWorth)
		}
		if plan.boundary <= 1 || rows[plan.boundary-1].Role == "summary" {
			t.Fatalf("minWorth=%d 切点 %d 不能只覆盖既有摘要行（前缀末行 role=%s）", minWorth, plan.boundary, rows[plan.boundary-1].Role)
		}
	}
}

// 压缩后主请求必须仍然带着尾部原文（尤其是用户刚发的「继续」），且每条摘要的 toId 都指向原文行。
func TestRunLoopCompactionAfterExistingSummaryKeepsTail(t *testing.T) {
	var mu sync.Mutex
	var requests []windowRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req windowRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("读取模型请求失败: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, req)
		n := len(requests)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if windowIsSummary(req) {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", fakeSummary(n))
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"继续完成待办\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	s := newLongRunTestService(t, srv.URL, nil)
	sess := mustCreateSession(t, s, "长会话压缩", "running", nil)
	id := sess.ID
	oldEnd := windowRow(t, s, id, "user", "最初请求", "")
	windowRow(t, s, id, "summary", strings.Repeat("旧摘要", 800), windowMeta(oldEnd, 503, true))

	const callsN = 50
	calls := make([]llm.ToolCall, callsN)
	for i := range calls {
		calls[i] = llmCall(fmt.Sprintf("c%d", i), "read_file", `{"path":"/x"}`)
	}
	batch := model.OpsAgentMessage{SessionID: id, Role: "assistant", Meta: metaToolCallsJSON(calls)}
	if err := s.db.Create(&batch).Error; err != nil {
		t.Fatal(err)
	}
	tools := make([]model.OpsAgentMessage, callsN)
	body := strings.Repeat("量", 2300)
	for i := range tools {
		tools[i] = model.OpsAgentMessage{SessionID: id, Role: "tool", ToolName: "read_file", ToolBatchID: batch.ID,
			Meta: metaToolJSON(fmt.Sprintf("c%d", i)), Content: fmt.Sprintf("out%d %s", i, body)}
	}
	if err := s.db.CreateInBatches(&tools, 100).Error; err != nil {
		t.Fatal(err)
	}
	after := make([]model.OpsAgentMessage, 370)
	for i := range after {
		after[i] = model.OpsAgentMessage{SessionID: id, Role: "user", Content: fmt.Sprintf("后续 %d 消息内容填充一点点文本", i)}
	}
	if err := s.db.CreateInBatches(&after, 100).Error; err != nil {
		t.Fatal(err)
	}
	windowRow(t, s, id, "user", "继续", "")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s.runLoop(id, ctx, &sessionRun{cancel: cancel})

	got, err := s.GetSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "idle" {
		t.Fatalf("会话应正常完成，实际 status=%s err=%q", got.Status, got.Error)
	}
	mu.Lock()
	reqs := append([]windowRequest(nil), requests...)
	mu.Unlock()
	if len(reqs) < 2 {
		t.Fatalf("应至少有一次摘要和一次对话请求，实际 %d 次", len(reqs))
	}
	last := reqs[len(reqs)-1]
	if windowIsSummary(last) {
		t.Fatal("最后一条请求应是对话请求而不是摘要请求")
	}
	if len(last.Messages) < 4 || !strings.Contains(last.text(), "继续") {
		t.Fatalf("压缩后的对话请求丢了尾部原文: messages=%d 含继续=%t", len(last.Messages), strings.Contains(last.text(), "继续"))
	}
	for i, req := range reqs[:len(reqs)-1] {
		if !windowIsSummary(req) {
			t.Fatalf("第 %d 条请求应为摘要请求", i+1)
		}
	}

	var summaries []model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = ?", id, "summary").Find(&summaries).Error; err != nil {
		t.Fatal(err)
	}
	for _, sm := range summaries {
		var cover summaryCoverage
		if json.Unmarshal([]byte(sm.Meta), &cover) != nil || !cover.Continuous {
			continue
		}
		var n int64
		if err := s.db.Model(&model.OpsAgentMessage{}).
			Where("session_id = ? AND role NOT IN ? AND id = ?", id, []string{"summary", noteRole}, cover.ToID).
			Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("摘要 id=%d 的 toId=%d 指向的不是原文行: %s", sm.ID, cover.ToID, sm.Meta)
		}
	}
}
