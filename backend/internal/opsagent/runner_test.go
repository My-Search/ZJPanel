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

// runLoop 流式挂死自愈：第一轮流式响应吐一段思考后静默挂死（空闲超时），
// runner 应定稿半截内容为独立一行并自动重试，第二轮正常完成 → 会话 idle。
// 修复前：SSE 读取无空闲超时，半开连接会让 runLoop 永久阻塞（会话一直"已工作"）。
func TestRunLoopSelfHealOnStreamIdle(t *testing.T) {
	llm.SetStreamIdleTimeout(300 * time.Millisecond)
	defer llm.SetStreamIdleTimeout(180 * time.Second)

	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			// 第一轮：吐一段推理后挂死（触发空闲看门狗）
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"卡住前的思考\"}}]}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		// 第二轮：正常完成（无工具调用）
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"恢复后的回答\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	db := testDB(t)
	// :memory: SQLite 每个连接是独立数据库——本测试有 runLoop/轮询两个 goroutine 并发访问，
	// 连接池开出第二个连接就会"看不到"已迁移的表；限单连接强制串行复用。
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	s := &Service{db: db, hub: ws.NewHub(), reg: mcp.NewRegistry(), llm: llm.NewClient()}
	if err := s.SaveLLM(srv.URL, "", "test-model", 300000, nil, ""); err != nil {
		t.Fatalf("保存模型配置失败: %v", err)
	}
	sess, err := s.CreateSession("测试自愈", "manual", nil, "user", "你好", "observe")
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	s.db.Model(sess).Update("status", "running") // CreateSession 初始 idle，先置 running 供轮询判定终态

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &sessionRun{cancel: cancel, confirmCh: make(chan confirmReply)}
	go s.runLoop(sess.ID, ctx, run)

	// 轮询到终态（自愈 ≈ 300ms 看门狗 + 立即重试，给 10s 余量）
	deadline := time.Now().Add(10 * time.Second)
	for {
		cur, _ := s.GetSession(sess.ID)
		if cur != nil && cur.Status != "running" {
			if cur.Status != "idle" {
				t.Fatalf("会话终态 = %s（%s），期望自愈后 idle", cur.Status, cur.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			var rows []model.OpsAgentMessage
			s.db.Where("session_id = ?", sess.ID).Order("id asc").Find(&rows)
			t.Fatalf("会话未在期限内完成自愈（仍 running）——流式挂死未被看门狗打断；llm 请求数=%d, 消息行=%+v",
				atomic.LoadInt32(&calls), rows)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 断言消息行：user → 半截思考的 assistant 行（定稿保留）→ 恢复后的回答行
	var rows []model.OpsAgentMessage
	if err := s.db.Where("session_id = ?", sess.ID).Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("查询消息失败: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("消息行数 = %d, 期望 3（user + 半截 assistant + 恢复 assistant）", len(rows))
	}
	if rows[0].Role != "user" || rows[0].Content != "你好" {
		t.Fatalf("第 1 行应为用户消息: %+v", rows[0])
	}
	if rows[1].Role != "assistant" || rows[1].Reasoning != "卡住前的思考" || rows[1].Content != "" {
		t.Fatalf("第 2 行应为定稿的半截思考行: %+v", rows[1])
	}
	if rows[2].Role != "assistant" || rows[2].Content != "恢复后的回答" {
		t.Fatalf("第 3 行应为重试后的回答行: %+v", rows[2])
	}
}
