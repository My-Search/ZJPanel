package opsagent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/ws"
)

// queueLLM 顺序回答的最小 SSE 模型服务：第 n 次调用回「答n」。
func queueLLM(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"答%d\"}}]}\n\ndata: [DONE]\n\n", n)
	}))
	return srv, &calls
}

func newQueueTestService(t *testing.T, url string) *Service {
	t.Helper()
	db := testDB(t)
	// :memory: SQLite 每个连接是独立库：runner 与测试并发访问，必须收敛到单连接
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	s := &Service{db: db, hub: ws.NewHub(), reg: mcp.NewRegistry(), llm: llm.NewClient(), runs: map[uint]*sessionRun{}}
	if err := s.SaveLLM(url, "", "test-model", 300000, nil, ""); err != nil {
		t.Fatalf("保存模型配置失败: %v", err)
	}
	return s
}

func waitSettled(t *testing.T, s *Service, id uint, timeout time.Duration) *model.OpsAgentSession {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		sess, err := s.GetSession(id)
		if err == nil && sess.Status == "idle" && len(s.ListQueue(id)) == 0 {
			return sess
		}
		if time.Now().After(deadline) {
			var rows []model.OpsAgentMessage
			s.db.Where("session_id = ?", id).Order("id asc").Find(&rows)
			t.Fatalf("会话未在期限内跑完排队（status=%v 队列=%d 消息=%+v）", sess, len(s.ListQueue(id)), rows)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 运行中连续入队多条：当前一轮正常完成后逐个出队、每次只发一条，顺序与内容不丢。
func TestQueueDrainsOneByOneAfterTurn(t *testing.T) {
	srv, _ := queueLLM(t)
	defer srv.Close()
	s := newQueueTestService(t, srv.URL)

	sess, err := s.CreateSession("排队逐条", "manual", nil, "user", "开始", "observe")
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	if err := s.StartRunner(sess); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	// 无论第一轮是否已经结束（请求与完成竞态），这两条都必须按顺序各自成轮送达
	if err := s.EnqueueMessage(sess.ID, "第二条"); err != nil {
		t.Fatalf("排队第二条失败: %v", err)
	}
	if err := s.EnqueueMessage(sess.ID, "第三条"); err != nil {
		t.Fatalf("排队第三条失败: %v", err)
	}
	waitSettled(t, s, sess.ID, 10*time.Second)

	var rows []model.OpsAgentMessage
	if err := s.db.Where("session_id = ?", sess.ID).Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("查询消息失败: %v", err)
	}
	want := []struct{ role, content string }{
		{"user", "开始"},
		{"assistant", "答1"},
		{"user", "第二条"},
		{"assistant", "答2"},
		{"user", "第三条"},
		{"assistant", "答3"},
	}
	if len(rows) != len(want) {
		t.Fatalf("消息行数 = %d, 期望 %d: %+v", len(rows), len(want), rows)
	}
	for i, w := range want {
		if rows[i].Role != w.role || rows[i].Content != w.content {
			t.Fatalf("第 %d 行 = %s/%q, 期望 %s/%q", i+1, rows[i].Role, rows[i].Content, w.role, w.content)
		}
	}
}

// 会话被手动停止/出错后队列保持暂停（不偷偷执行）；用户点某条的「立即发送」才取出这一条开跑。
func TestQueuePausedUntilPromoted(t *testing.T) {
	srv, _ := queueLLM(t)
	defer srv.Close()
	s := newQueueTestService(t, srv.URL)

	sess, err := s.CreateSession("排队暂停", "manual", nil, "user", "", "observe")
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	s.db.Model(sess).Updates(map[string]any{"status": "interrupted", "error": "已手动停止"})
	if err := s.EnqueueMessage(sess.ID, "暂停中的排队"); err != nil {
		t.Fatalf("排队失败: %v", err)
	}
	var cnt int64
	s.db.Model(&model.OpsAgentMessage{}).Where("session_id = ?", sess.ID).Count(&cnt)
	if cnt != 0 {
		t.Fatalf("暂停会话不应自动发送排队消息，却新增了 %d 条消息", cnt)
	}
	items := s.ListQueue(sess.ID)
	if len(items) != 1 {
		t.Fatalf("队列应有 1 条, 实际 %d", len(items))
	}

	interrupted, err := s.PromoteQueued(sess.ID, items[0].ID)
	if err != nil {
		t.Fatalf("立即发送失败: %v", err)
	}
	if interrupted {
		t.Fatal("无 runner 的会话不应报告打断")
	}
	waitSettled(t, s, sess.ID, 10*time.Second)

	var rows []model.OpsAgentMessage
	s.db.Where("session_id = ?", sess.ID).Order("id asc").Find(&rows)
	if len(rows) != 2 || rows[0].Role != "user" || rows[0].Content != "暂停中的排队" ||
		rows[1].Role != "assistant" || rows[1].Content != "答1" {
		t.Fatalf("立即发送后消息序列不符: %+v", rows)
	}
}

// 「立即发送」在运行中：消息以优先项入队，并取消当前 runner；runner 退出后 drainQueue 会下发它。
func TestInterruptSendQueuesPriorityAndCancels(t *testing.T) {
	s := &Service{db: testDB(t), runs: map[uint]*sessionRun{}}
	sess, err := s.CreateSession("立即发送", "manual", nil, "user", "", "observe")
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	s.db.Model(sess).Update("status", "running")
	ctx, cancel := context.WithCancel(context.Background())
	run := &sessionRun{cancel: cancel, confirmCh: make(chan confirmReply, 1)}
	s.runs[sess.ID] = run
	defer func() {
		cancel()
		delete(s.runs, sess.ID)
	}()

	interrupted, err := s.InterruptSend(sess.ID, "打断并立刻处理这条")
	if err != nil {
		t.Fatalf("立即发送失败: %v", err)
	}
	if !interrupted {
		t.Fatal("运行中的会话应立即发送应报告打断")
	}
	if ctx.Err() == nil {
		t.Fatal("立即发送应取消当前 runner")
	}
	items := s.ListQueue(sess.ID)
	if len(items) != 1 || !items[0].Priority || items[0].Content != "打断并立刻处理这条" {
		t.Fatalf("排队项不符: %+v", items)
	}
}

// 优先项始终排在普通排队项之前：保证「立即发送」不被更早的普通消息挡住。
func TestQueuePriorityOrder(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess, err := s.CreateSession("优先级", "manual", nil, "user", "", "observe")
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	s.db.Create(&model.OpsAgentQueueItem{SessionID: sess.ID, Content: "普通1"})
	s.db.Create(&model.OpsAgentQueueItem{SessionID: sess.ID, Content: "普通2"})
	s.db.Create(&model.OpsAgentQueueItem{SessionID: sess.ID, Content: "优先", Priority: true})

	items := s.ListQueue(sess.ID)
	if len(items) != 3 || items[0].Content != "优先" || items[1].Content != "普通1" || items[2].Content != "普通2" {
		t.Fatalf("队列顺序错误: %+v", items)
	}
	item, ok, err := s.takeQueueItem(sess.ID)
	if err != nil {
		t.Fatalf("出队失败: %v", err)
	}
	if !ok || item.Content != "优先" {
		t.Fatalf("出队应取优先项，得到 %+v ok=%v", item, ok)
	}
	items = s.ListQueue(sess.ID)
	if len(items) != 2 || items[0].Content != "普通1" {
		t.Fatalf("优先项应只出队一条: %+v", items)
	}
}
