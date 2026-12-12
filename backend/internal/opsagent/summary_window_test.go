package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 只观察发给 OpenAI 兼容端点的 JSON，不用 buildContext 的返回值代替真正的请求。
type windowWireMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID string `json:"id"`
	} `json:"tool_calls"`
}

type windowRequest struct {
	Stream   bool                `json:"stream"`
	Messages []windowWireMessage `json:"messages"`
}

func (r windowRequest) text() string {
	var b strings.Builder
	for _, m := range r.Messages {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return b.String()
}

func fakeSummary(n int) string { return fmt.Sprintf("摘要回执<%d>", n) }

// 摘要请求只有一个 user 消息；对话请求首条是 system。用它区分两类请求，
// 不依赖 stream 字段（摘要现在也走流式，避免非流式客户端的 120 秒整体超时）。
func windowIsSummary(req windowRequest) bool {
	return len(req.Messages) == 1 && req.Messages[0].Role == "user"
}

func windowModel(t *testing.T, emptySummary bool) (*Service, func() []windowRequest) {
	t.Helper()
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
		summary := windowIsSummary(req)
		if req.Stream {
			content := "检查完毕"
			if summary {
				content = fakeSummary(n)
				if emptySummary {
					content = ""
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", content)
			return
		}
		content := fakeSummary(n)
		if !summary {
			content = "检查完毕"
		}
		if emptySummary && summary {
			content = ""
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, content)
	}))
	t.Cleanup(srv.Close)
	return newLongRunTestService(t, srv.URL, nil), func() []windowRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

func windowRow(t *testing.T, s *Service, id uint, role, content, meta string) uint {
	t.Helper()
	r := model.OpsAgentMessage{SessionID: id, Role: role, Content: content, Meta: meta}
	if err := s.db.Create(&r).Error; err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func windowMeta(toID uint, count int, continuous bool) string {
	if !continuous { // 真实旧摘要没有 continuous 字段。
		return fmt.Sprintf(`{"toId":%d,"count":%d}`, toID, count)
	}
	return fmt.Sprintf(`{"toId":%d,"count":%d,"continuous":true}`, toID, count)
}

func windowRecentTurn(t *testing.T, s *Service, id uint) uint {
	t.Helper()
	first := windowRow(t, s, id, "user", "只检查，不修改", "")
	calls := []llm.ToolCall{llmCall("read-status", "inspect_status", "{}")}
	batch := windowRow(t, s, id, "assistant", "", metaToolCallsJSON(calls))
	r := model.OpsAgentMessage{SessionID: id, Role: "tool", ToolName: calls[0].Name, ToolBatchID: batch,
		Content: "本次检查结果：磁盘剩余 73 GiB", Meta: metaToolJSON(calls[0].ID)}
	if err := s.db.Create(&r).Error; err != nil {
		t.Fatal(err)
	}
	return first
}

func assertRecentTurn(t *testing.T, req windowRequest) {
	t.Helper()
	if !req.Stream || len(req.Messages) < 3 {
		t.Fatalf("未收到带最近一轮的流式请求，stream=%t messages=%d", req.Stream, len(req.Messages))
	}
	tail := req.Messages[len(req.Messages)-3:]
	if tail[0].Role != "user" || tail[0].Content != "只检查，不修改" ||
		tail[1].Role != "assistant" || len(tail[1].ToolCalls) != 1 || tail[1].ToolCalls[0].ID != "read-status" ||
		tail[2].Role != "tool" || tail[2].ToolCallID != "read-status" || tail[2].Content != "本次检查结果：磁盘剩余 73 GiB" {
		t.Fatalf("模型未收到原样的用户限制、调用声明、配对结果（按此顺序）: %+v", tail)
	}
}

func runWindowSession(t *testing.T, s *Service, sess *model.OpsAgentSession, wantStatus string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s.runLoop(sess.ID, ctx, &sessionRun{cancel: cancel})
	got, err := s.GetSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != wantStatus {
		t.Fatalf("会话应为 %s，实际 %s: %s", wantStatus, got.Status, got.Error)
	}
}

func windowUsers(t *testing.T, s *Service, id uint, from, to int) []model.OpsAgentMessage {
	t.Helper()
	rows := make([]model.OpsAgentMessage, 0, to-from+1)
	for n := from; n <= to; n++ {
		rows = append(rows, model.OpsAgentMessage{SessionID: id, Role: "user", Content: fmt.Sprintf("raw[%d]", n)})
	}
	if err := s.db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// 展示窗口有界；先取最近 N 条原文，再按正序呈现。摘要和 note 不能吃掉原文名额。
func TestSessionRowsCapsLatestOriginalTail(t *testing.T) {
	for _, anchored := range []bool{false, true} {
		t.Run(fmt.Sprintf("summary=%t", anchored), func(t *testing.T) {
			s := &Service{db: testDB(t)}
			id := mustCreateSession(t, s, "估算", "idle", nil).ID
			seed := windowRow(t, s, id, "user", "已归档", "")
			tail := windowUsers(t, s, id, 0, 424)
			if anchored {
				windowRow(t, s, id, "summary", "最近可信摘要", windowMeta(seed, 1, true))
			}
			windowRow(t, s, id, noteRole, "不计入原文", "")
			tail = append(tail, windowUsers(t, s, id, 425, 425)...)
			got := s.sessionRows(id)
			if len(got) != 400 {
				t.Fatalf("展示窗口应为 400 条，实际 %d", len(got))
			}
			if anchored {
				if got[0].Role != "summary" || got[0].Content != "最近可信摘要" {
					t.Fatal("首行不是可信摘要")
				}
				got = got[1:]
			}
			want := tail[len(tail)-len(got):]
			for i := range got {
				if got[i].ID != want[i].ID {
					t.Fatalf("原文[%d] ID=%d，应为 %d", i, got[i].ID, want[i].ID)
				}
			}
		})
	}
}

// 模拟真实旧链：第一次摘要与它的 toId 之间留着未归档事件；第二次从第一次摘要的
// 插入 ID 向后读，漏掉该事件，却把自己的覆盖边界推进到更后面。
func TestRunLoopRebuildsGappedLegacySummaryChain(t *testing.T) {
	s, requests := windowModel(t, false)
	sess := mustCreateSession(t, s, "旧链", "running", nil)
	id := sess.ID
	base := windowRow(t, s, id, "user", "最初请求", "")
	windowRow(t, s, id, "event", "原文漏段<gap>", "")
	windowRow(t, s, id, "summary", "可信旧锚点<base>", windowMeta(base, 1, false))
	end := windowRow(t, s, id, "user", "后续原文<after>", "")
	firstRecent := windowRecentTurn(t, s, id)
	windowRow(t, s, id, "summary", "漏段的旧摘要<invalid-chain>", windowMeta(end, 2, false))
	runWindowSession(t, s, sess, "idle")
	calls := requests()
	if len(calls) < 2 {
		t.Fatalf("断档旧链必须先用原文补摘要，再发送 ChatStream，实际 %d 次请求", len(calls))
	}
	var prompts strings.Builder
	for _, req := range calls[:len(calls)-1] {
		if !windowIsSummary(req) {
			t.Fatal("旧链尚未修复就发出了操作请求")
		}
		prompts.WriteString(req.text())
	}
	for _, marker := range []string{"可信旧锚点<base>", "原文漏段<gap>", "后续原文<after>"} {
		if !strings.Contains(prompts.String(), marker) {
			t.Errorf("用于重建的摘要请求没有 %q", marker)
		}
	}
	for _, req := range calls {
		if strings.Contains(req.text(), "<invalid-chain>") {
			t.Fatal("带有已知断档的旧摘要又被喂给模型")
		}
	}
	last := calls[len(calls)-1]
	assertRecentTurn(t, last)
	if !strings.Contains(last.text(), fakeSummary(len(calls)-1)) {
		t.Fatal("修复完成后的实际操作请求未使用重建的摘要")
	}
	var latest model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = 'summary'", id).Order("id DESC").First(&latest).Error; err != nil {
		t.Fatal(err)
	}
	var m struct {
		ToID       uint `json:"toId"`
		Continuous bool `json:"continuous"`
	}
	if err := json.Unmarshal([]byte(latest.Meta), &m); err != nil || !m.Continuous || m.ToID < end || m.ToID >= firstRecent {
		t.Fatalf("新摘要必须连续覆盖旧链缺口，但不覆盖近期原文: meta=%s", latest.Meta)
	}
}

// 第一次旧摘要也可能已经从超过 400 行的硬截窗口中生成，不能仅因没有前驱而相信它。
// 让跨度超过两页。模型只回一个回执号，所以所有 raw[n] 必须各自实际出现一次、按序无缝接续。
func TestRunLoopContinuouslyCompactsOversizedOriginalHistory(t *testing.T) {
	s, requests := windowModel(t, false)
	// 收紧摘要预算，强制多段连续摘要（默认预算足以一次装下 820 条短消息）。
	s.summaryBudget = 900
	sess := mustCreateSession(t, s, "超窗旧库", "running", nil)
	const total = 820
	rows := windowUsers(t, s, sess.ID, 0, total-1)
	windowRow(t, s, sess.ID, "summary", "被截窗的旧摘要<truncated>", windowMeta(rows[total-4].ID, 397, false))
	windowRecentTurn(t, s, sess.ID)
	runWindowSession(t, s, sess, "idle")
	calls := requests()
	if len(calls) < 3 {
		t.Fatalf("820 条历史应至少经过两次连续摘要再操作，实际 %d 次请求", len(calls))
	}
	var seen []string
	marker := regexp.MustCompile(`raw\[\d+\]`)
	for i, req := range calls {
		last := i == len(calls)-1
		if windowIsSummary(req) == last {
			t.Fatalf("第 %d 次请求应为摘要/对话的另一类，实际 summary=%t", i+1, windowIsSummary(req))
		}
		text := req.text()
		if strings.Contains(text, "<truncated>") || (i > 0 && !strings.Contains(text, fakeSummary(i))) {
			t.Fatalf("第 %d 次请求使用截断的旧摘要或未合并上一轮回执", i+1)
		}
		seen = append(seen, marker.FindAllString(text, -1)...)
	}
	if len(seen) != total {
		t.Fatalf("共 %d 条原文，模型实际见到 %d 条", total, len(seen))
	}
	for i, key := range seen {
		if key != rows[i].Content {
			t.Fatalf("原文在位置 %d 发生跳跃或重复: %s", i, key)
		}
	}
	assertRecentTurn(t, calls[len(calls)-1])
}

// 摘要彻底失败时不能让会话永久卡死：写入显式的缺口摘要（标记 degraded）继续本轮，
// 原文一条不删，且绝不带截断的原文去请求模型。
func TestRunLoopDegradesWithMarkedGapOnSummaryFailure(t *testing.T) {
	s, requests := windowModel(t, true)
	sess := mustCreateSession(t, s, "不可截窗", "running", nil)
	windowUsers(t, s, sess.ID, 0, 404)
	runWindowSession(t, s, sess, "idle")
	calls := requests()
	if len(calls) == 0 {
		t.Fatal("超窗后没有尝试重建摘要")
	}
	last := calls[len(calls)-1]
	if windowIsSummary(last) {
		t.Fatal("摘要失败后应仍能发出对话请求，而不是卡在重建")
	}
	if !strings.Contains(last.text(), "摘要生成失败") {
		t.Fatal("对话请求应带上明确标记的缺口摘要")
	}
	var users int64
	if err := s.db.Model(&model.OpsAgentMessage{}).Where("session_id = ? AND role = ?", sess.ID, "user").Count(&users).Error; err != nil || users != 405 {
		t.Fatalf("原文不应被删除: count=%d err=%v", users, err)
	}
	var gap model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = ? AND meta LIKE ?", sess.ID, "summary", `%"degraded":true%`).First(&gap).Error; err != nil {
		t.Fatalf("应写入缺口摘要: %v", err)
	}
	if !strings.Contains(gap.Content, "摘要生成失败") {
		t.Fatalf("缺口摘要应明确说明失败与原文仍在: %q", gap.Content)
	}
}

// 摘要请求被模型以「上下文超限」拒绝时，应按更小的安全切点重试并最终成功，
// 而不是直接把整段降级成缺口摘要。
func TestSummarySplitsOnContextLength(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req windowRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if windowIsSummary(req) {
			n := len([]rune(req.text()))
			mu.Lock()
			sizes = append(sizes, n)
			mu.Unlock()
			if n > 1200 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"This model's maximum context length is 1200 tokens"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"缩小后的摘要\"}}]}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"检查完毕\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	s := newLongRunTestService(t, srv.URL, nil)
	s.summaryBudget = 1600
	sess := mustCreateSession(t, s, "折半重试", "running", nil)
	const total = 405
	rows := make([]model.OpsAgentMessage, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: strings.Repeat("调", 80)})
	}
	if err := s.db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	runWindowSession(t, s, sess, "idle")
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) < 2 {
		t.Fatalf("应至少一次被拒 + 一次折半重试，实际 %d 次摘要请求: %v", len(sizes), sizes)
	}
	if sizes[0] <= 1200 {
		t.Fatalf("首次摘要请求应触发超限，实际 %d 字符", sizes[0])
	}
	if sizes[len(sizes)-1] > 1200 {
		t.Fatalf("折半后的摘要请求仍未收敛: %v", sizes)
	}
	var gaps int64
	if err := s.db.Model(&model.OpsAgentMessage{}).Where("session_id = ? AND meta LIKE ?", sess.ID, `%"degraded":true%`).Count(&gaps).Error; err != nil || gaps != 0 {
		t.Fatalf("折半重试成功时不应产生缺口摘要: count=%d err=%v", gaps, err)
	}
}

func TestSessionRowsRejectsInvalidSummaryBoundary(t *testing.T) {
	s := &Service{db: testDB(t)}
	id := mustCreateSession(t, s, "边界", "idle", nil).ID
	foreign := windowRow(t, s, mustCreateSession(t, s, "其它会话", "idle", nil).ID, "user", "跨会话", "")
	base := windowRow(t, s, id, "user", "已覆盖", "")
	anchor := windowRow(t, s, id, "summary", "可信", windowMeta(base, 1, true))
	note := windowRow(t, s, id, noteRole, "仅展示", "")
	before := windowRow(t, s, id, "user", "未覆盖，先于坏摘要插入", "")
	bad := windowRow(t, s, id, "summary", "伪摘要", "")
	after := windowRow(t, s, id, "event", "未覆盖，后于坏摘要插入", "")
	for name, meta := range map[string]string{
		"malformed": `{`, "missing": `{"continuous":true}`, "zero": windowMeta(0, 1, true),
		"negative": `{"toId":-1,"continuous":true}`, "fraction": `{"toId":1.5,"continuous":true}`,
		"self": windowMeta(bad, 1, true), "future": windowMeta(after, 1, true),
		"foreign": windowMeta(foreign, 1, true), "summary": windowMeta(anchor, 1, true), "note": windowMeta(note, 1, true),
	} {
		t.Run(name, func(t *testing.T) {
			if err := s.db.Model(&model.OpsAgentMessage{}).Where("id = ?", bad).Update("meta", meta).Error; err != nil {
				t.Fatal(err)
			}
			var ids []uint
			for _, r := range s.sessionRows(id) {
				ids = append(ids, r.ID)
			}
			if want := []uint{anchor, before, after}; !slices.Equal(ids, want) {
				t.Fatalf("非法 toId=%s 应退回可信锚点并保留全部尾部: got=%v want=%v", meta, ids, want)
			}
		})
	}
}
