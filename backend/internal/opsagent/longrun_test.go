package opsagent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/ws"
)

func newLongRunTestService(t *testing.T, url string, reg *mcp.Registry) *Service {
	t.Helper()
	db := testDB(t)
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if reg == nil {
		reg = mcp.NewRegistry()
	}
	s := &Service{db: db, hub: ws.NewHub(), reg: reg, llm: llm.NewClient(),
		runs: map[uint]*sessionRun{}, inspectEntries: map[string]any{}, dataDir: t.TempDir()}
	if url != "" {
		if err := s.SaveLLM(url, "", "test-model", 300000, nil, ""); err != nil {
			t.Fatalf("保存模型配置失败: %v", err)
		}
	}
	return s
}

func waitSessionStatus(t *testing.T, s *Service, id uint, want func(*model.OpsAgentSession) bool, timeout time.Duration) *model.OpsAgentSession {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		sess, err := s.GetSession(id)
		if err == nil && want(sess) {
			return sess
		}
		if time.Now().After(deadline) {
			t.Fatalf("会话未在期限内到达期望状态: %+v", sess)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// 拒绝确认后必须立即回到 running，且迟到的确认不能把 true 留给下一个处置动作。
func TestConfirmRejectRestoresRunningAndRejectsStaleApproval(t *testing.T) {
	var llmCalls int32
	var toolRuns int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&llmCalls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"host_ban_ip\",\"arguments\":\"{}\"}}]}}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"已完成\"}}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	reg := mcp.NewRegistry()
	if err := reg.Register(&mcp.Tool{Name: "host_ban_ip", Mutating: true, Handler: func(map[string]any) (string, error) {
		atomic.AddInt32(&toolRuns, 1)
		return "ok", nil
	}}); err != nil {
		t.Fatalf("注册工具失败: %v", err)
	}
	s := newLongRunTestService(t, srv.URL, reg)
	sess, err := s.CreateSession("确认拒绝", "manual", nil, "user", "封禁", ModeConfirm)
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	if err := s.StartRunner(sess); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool { return x.Status == "waiting_confirm" }, 5*time.Second)

	card := s.ActiveApproval(sess.ID)
	if card == nil {
		t.Fatal("等待确认时应返回活动卡片")
	}
	if err := s.Confirm(sess.ID, card.CallID, card.MessageID, false); err != nil {
		t.Fatalf("拒绝失败: %v", err)
	}
	waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool { return x.Status != "waiting_confirm" }, 2*time.Second)

	// 拒绝后若还能成功确认，迟到批准会被下一个动作消费——这里必须直接拒绝。
	if err := s.Confirm(sess.ID, card.CallID, card.MessageID, true); err == nil {
		t.Fatal("拒绝后会话不应再接受确认请求")
	}
	waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool { return x.Status == "idle" }, 5*time.Second)
	if got := atomic.LoadInt32(&toolRuns); got != 0 {
		t.Fatalf("用户拒绝后工具不应执行，实际执行 %d 次", got)
	}
}

// 连续三次流式空闲后必须明确报「空闲超时」，不能把 nil 传给 fail 触发空指针。
func TestRunLoopThreeIdleTimeoutsFailWithReason(t *testing.T) {
	llm.SetStreamIdleTimeout(200 * time.Millisecond)
	llm.SetStreamFirstByteTimeout(200 * time.Millisecond)
	t.Cleanup(func() {
		llm.SetStreamIdleTimeout(180 * time.Second)
		llm.SetStreamFirstByteTimeout(10 * time.Minute)
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer srv.Close()

	s := newLongRunTestService(t, srv.URL, nil)
	sess, err := s.CreateSession("三次空闲", "manual", nil, "user", "你好", ModeObserve)
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	if err := s.StartRunner(sess); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	got := waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool {
		return x.Status == "error" || x.Status == "interrupted"
	}, 10*time.Second)
	if !strings.Contains(got.Error, "空闲") {
		t.Fatalf("会话错误应说明流式空闲超时，实际 %q", got.Error)
	}
	if strings.Contains(got.Error, "内部异常") {
		t.Fatalf("空闲超时不应触发内部异常: %q", got.Error)
	}
}

func TestSessionRowsUsesLatestSummaryWindow(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess := model.OpsAgentSession{Title: "long", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	if err := s.db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	mkUsers := func(from, to int) uint {
		rows := make([]model.OpsAgentMessage, 0, to-from+1)
		for i := from; i <= to; i++ {
			rows = append(rows, model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: fmt.Sprintf("m%d", i)})
		}
		if err := s.db.CreateInBatches(rows, 100).Error; err != nil {
			t.Fatal(err)
		}
		return rows[len(rows)-1].ID
	}
	mkSummary := func(toID uint, count int, content string) {
		meta := fmt.Sprintf(`{"toId":%d,"count":%d,"continuous":true}`, toID, count)
		if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "summary", Content: content, Meta: meta}).Error; err != nil {
			t.Fatal(err)
		}
	}

	mkSummary(mkUsers(1, 450), 450, "旧摘要")
	boundary := mkUsers(451, 470)
	mkUsers(471, 473) // 先于新摘要落库，但不在它覆盖的 toId 范围内。
	mkSummary(boundary, 470, "新摘要")
	mkUsers(474, 475)

	rows := s.sessionRows(sess.ID)
	if len(rows) != 6 {
		t.Fatalf("有效上下文应=最新摘要+5条新消息，实际 %d: %+v", len(rows), rows)
	}
	if rows[0].Role != "summary" || rows[0].Content != "新摘要" {
		t.Fatalf("首行应为最新摘要，实际 %+v", rows[0])
	}
	if rows[len(rows)-1].Content != "m475" {
		t.Fatalf("末行应为最新消息，实际 %+v", rows[len(rows)-1])
	}
	if len(rows) > compactionTriggerRows {
		t.Fatalf("已压缩会话不应再次触发行数压缩：有效行 %d > %d", len(rows), compactionTriggerRows)
	}

	msgs := s.buildContext(&sess, nil, nil)
	if len(msgs) != 7 { // system + summary + 5 user
		t.Fatalf("上下文消息数=%d，期望 7: %+v", len(msgs), msgs)
	}
	if msgs[1].Role != "system" || !strings.Contains(msgs[1].Content, "新摘要") {
		t.Fatalf("最新摘要未注入上下文: %+v", msgs[1])
	}
	for i, m := range msgs[2:] {
		if want := fmt.Sprintf("m%d", 471+i); m.Role != "user" || m.Content != want {
			t.Fatalf("边界后第 %d 条应为 %s，实际 %+v", i+1, want, m)
		}
	}
}

func TestMessagesBeforeIDPagination(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess := model.OpsAgentSession{Title: "t", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	if err := s.db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 250; i++ {
		if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: fmt.Sprintf("m%d", i)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	latest := s.Messages(sess.ID, 0, 0, 200)
	if len(latest) != 200 {
		t.Fatalf("首屏应 200 条，实际 %d", len(latest))
	}
	older := s.Messages(sess.ID, 0, latest[0].ID, 100)
	if len(older) != 50 {
		t.Fatalf("更早一页应 50 条，实际 %d", len(older))
	}
	if older[len(older)-1].ID >= latest[0].ID {
		t.Fatalf("更早一页必须在 beforeId 之前: %d >= %d", older[len(older)-1].ID, latest[0].ID)
	}
}

func TestMessagesSessionIDIndexExists(t *testing.T) {
	db := testDB(t)
	if !db.Migrator().HasIndex(&model.OpsAgentMessage{}, "idx_ops_msg_session_id") {
		t.Fatal("缺少 (session_id,id) 复合索引，长会话排序会走临时 B-Tree")
	}
}

func TestRetentionDefaultAndExplicitForever(t *testing.T) {
	s := &Service{db: testDB(t)}
	if got := s.AgentConfig().SessionRetentionDays; got != defaultSessionRetentionDays {
		t.Fatalf("新库默认保留天数 = %d，期望 %d", got, defaultSessionRetentionDays)
	}
	if err := s.SaveAgentConfig(AgentConfig{DefenseMode: ModeObserve, AttackMode: ModeAuto,
		Events: map[string]bool{}, SessionRetentionDays: 0, SessionRetentionSet: true}); err != nil {
		t.Fatal(err)
	}
	if got := s.AgentConfig().SessionRetentionDays; got != 0 {
		t.Fatalf("显式 0 应为永久保留，实际 %d", got)
	}
}

func TestHasActiveSource(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess := model.OpsAgentSession{Title: "t", Source: "event:x", SourceKey: "event:x|1.2.3.4", Status: "running", DefenseMode: ModeObserve}
	if err := s.db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	if !s.hasActiveSource("event:x|1.2.3.4") {
		t.Fatal("同源活跃会话应命中")
	}
	s.db.Model(&sess).Update("status", "idle")
	if s.hasActiveSource("event:x|1.2.3.4") {
		t.Fatal("终态会话不应再阻止新事件")
	}
}
