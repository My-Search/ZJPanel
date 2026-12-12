package opsagent

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

// 只登记，直测已进入 handler 的分支需要自己领取。
func testRegisteredCall(t *testing.T, s *Service, sessionID uint, c llm.ToolCall) registeredCall {
	t.Helper()
	batch, err := s.registerToolBatch(sessionID, 0, "", "", []llm.ToolCall{c})
	if err != nil {
		t.Fatal(err)
	}
	return batch[0]
}

func TestToolBatchRegisterRollback(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprint("streaming=", streaming), func(t *testing.T) {
			s := newLongRunTestService(t, "", nil)
			sess := mustSession(t, s, "rollback", "running")
			sink := newStreamSink(s, sess.ID)
			if streaming {
				if err := sink.delta(llm.StreamDelta{Kind: "content", Text: "正文"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.db.Exec(`CREATE TRIGGER fail_batch BEFORE INSERT ON ops_agent_messages WHEN NEW.tool_name='second' BEGIN SELECT RAISE(ABORT,'test rollback'); END`).Error; err != nil {
				t.Fatal(err)
			}
			batch, err := sink.register([]llm.ToolCall{llmCall("a", "first", "{}"), llmCall("b", "second", "{}")})
			if err == nil || len(batch) != 0 {
				t.Fatalf("未提交的调用可被分派: %v %+v", err, batch)
			}
			var rows []model.OpsAgentMessage
			if err := s.db.Find(&rows).Error; err != nil {
				t.Fatal(err)
			}
			if streaming {
				if len(rows) != 1 || rows[0].Meta != metaStreamingJSON() || rows[0].Content != "正文" {
					t.Fatalf("流式声明没有回滚: %+v", rows)
				}
			} else if len(rows) != 0 {
				t.Fatalf("遗留批次行: %+v", rows)
			}
		})
	}
}

func TestToolBatchDispatchFailureNeverRunsHandler(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := mustSession(t, s, "dispatch", "running")
	var runs atomic.Int32
	if err := s.reg.Register(&mcp.Tool{Name: "counter", Handler: func(map[string]any) (string, error) { runs.Add(1); return "ok", nil }}); err != nil {
		t.Fatal(err)
	}
	c := testRegisteredCall(t, s, sess.ID, llmCall("a", "counter", "{}"))
	if err := s.db.Exec(`CREATE TRIGGER fail_dispatch BEFORE UPDATE OF meta ON ops_agent_messages WHEN NEW.meta LIKE '%dispatching%' BEGIN SELECT RAISE(ABORT,'test dispatch'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if !s.execCall(sess.ID, sess, context.Background(), &sessionRun{}, c) || runs.Load() != 0 {
		t.Fatalf("阶段未写入仍执行，次数 %d", runs.Load())
	}
	var row model.OpsAgentMessage
	if err := s.db.First(&row, c.RowID).Error; err != nil || metaString(row.Meta, "phase") != "declared" {
		t.Fatalf("证据不符: %+v %v", row, err)
	}
}

func TestToolBatchResultAndFileChangeCommitTogether(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := mustSession(t, s, "file log", "running")
	args := fmt.Sprintf(`{"path":"/test","content":%q,"token":"not-for-display"}`, strings.Repeat("X", 5000))
	c := testRegisteredCall(t, s, sess.ID, llmCall("f", "write_file", args))
	if err := s.dispatchCall(c); err != nil {
		t.Fatal(err)
	}
	if err := s.dispatchCall(c); err == nil {
		t.Fatal("不能重复领取")
	}
	if err := s.db.Exec(`CREATE TRIGGER fail_log BEFORE INSERT ON ops_agent_file_changes BEGIN SELECT RAISE(ABORT,'test log'); END`).Error; err != nil {
		t.Fatal(err)
	}
	out := toolOutcome{Text: `{"ok":true}`, Attachments: []model.OpsAgentAttachmentRef{{ID: 17, Name: "screenshot"}}}
	if err := s.writeOutcome(c, out); err == nil {
		t.Fatal("文件记录失败应整笔回滚")
	}
	var row model.OpsAgentMessage
	if err := s.db.First(&row, c.RowID).Error; err != nil || metaString(row.Meta, "phase") != "dispatching" || len(row.Attachments) != 0 {
		t.Fatalf("提前宣告成功: %+v %v", row, err)
	}
	if err := s.db.Exec(`DROP TRIGGER fail_log`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.writeOutcome(c, out); err != nil {
		t.Fatal(err)
	}
	var rec model.OpsAgentFileChange
	if err := s.db.First(&rec).Error; err != nil || rec.ToolMessageID != c.RowID || rec.Arguments != args {
		t.Fatalf("文件还原参数丢失: %v", err)
	}
	if err := s.db.First(&row, c.RowID).Error; err != nil || row.Content != out.Text || len(row.Attachments) != 1 || strings.Contains(row.ToolArgs, "not-for-display") {
		t.Fatalf("工具行回写不正确: %v", err)
	}
}

func TestToolWaitCancellationIsNotProofOfFailure(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := mustSession(t, s, "cancel", "running")
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	tool := &mcp.Tool{Name: "fake", Handler: func(map[string]any) (string, error) { close(started); <-release; close(done); return "ok", nil }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan toolOutcome, 1)
	go func() { result <- s.executePanelTool(ctx, sess, tool, nil, "") }()
	<-started
	cancel()
	out := <-result
	close(release)
	<-done
	if !strings.Contains(out.Text, strings.Split(i18n.L("opsagent.tool_wait_unknown", map[string]any{"detail": "__detail__"}), "__detail__")[0]) {
		t.Fatalf("等待取消不等于操作失败: %s", out.Text)
	}
}
