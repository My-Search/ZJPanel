package opsagent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// fakeCommandProcess 内存假命令进程：延迟后写输出并正常退出；stop 立即结束。
type fakeCommandProcess struct {
	buf     *outputBuffer
	done    chan struct{}
	stopped chan struct{}
	once    sync.Once
	code    int
	err     error
}

func newFakeCommandProcess(delay time.Duration, output string, code int) *fakeCommandProcess {
	p := &fakeCommandProcess{
		buf: &outputBuffer{}, done: make(chan struct{}), stopped: make(chan struct{}), code: code,
	}
	go func() {
		select {
		case <-time.After(delay):
			if output != "" {
				_, _ = p.buf.Write([]byte(output))
			}
			close(p.done)
		case <-p.stopped:
			// 被终止：不再写输出，wait 由 stopped 通道返回。
		}
	}()
	return p
}

func (p *fakeCommandProcess) output() *outputBuffer { return p.buf }
func (p *fakeCommandProcess) wait() (int, error) {
	select {
	case <-p.done:
		return p.code, p.err
	case <-p.stopped:
		return -1, fmt.Errorf("命令已被终止")
	}
}
func (p *fakeCommandProcess) stop() {
	p.once.Do(func() { close(p.stopped) })
}

func newBackgroundTestService(t *testing.T) *Service {
	t.Helper()
	return &Service{db: testDBFile(t), runs: map[uint]*sessionRun{}, jobs: map[uint]*commandJob{}}
}

// 直测 handler 时也要经过与 runner 相同的登记、领取边界。
func dispatchedHandlerCall(t *testing.T, s *Service, sessionID uint, raw llm.ToolCall) registeredCall {
	t.Helper()
	call := testRegisteredCall(t, s, sessionID, raw)
	if err := s.dispatchCall(call); err != nil {
		t.Fatal(err)
	}
	return call
}

// 在已登记行的非空结果回写处断开，dispatching 和独立的任务表仍可正常落盘。
func rejectHandlerResult(t *testing.T, s *Service, call registeredCall) {
	t.Helper()
	if err := s.db.Exec(fmt.Sprintf(`CREATE TRIGGER reject_handler_result BEFORE UPDATE OF content ON ops_agent_messages
		WHEN NEW.id = %d AND NEW.content <> '' BEGIN SELECT RAISE(ABORT, 'result unavailable'); END`, call.RowID)).Error; err != nil {
		t.Fatal(err)
	}
}

// 一条调用即使跨过等待/后台/故障边界，也只能有原先登记的一行。
func onlyHandlerRow(t *testing.T, s *Service, call registeredCall) model.OpsAgentMessage {
	t.Helper()
	var rows []model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = ? AND tool_name = ?", call.SessionID, "tool", call.Name).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != call.RowID || rows[0].ToolBatchID != call.BatchID {
		t.Fatalf("工具结果没有唯一复用登记行 row=%d batch=%d: %+v", call.RowID, call.BatchID, rows)
	}
	return rows[0]
}

func mustHost(t *testing.T, s *Service, id uint, name string) {
	t.Helper()
	host := model.SshHost{ID: id, Name: name, Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "password", Local: false}
	if err := s.db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
}

// 前台执行期间不能在工具行输出占位文案：命令尚未返回，任何“执行中/已转后台”文本都不能提前出现。
func TestHostExecPendingHasNoOutput(t *testing.T) {
	s := newBackgroundTestService(t)
	mustHost(t, s, 9, "web-03")
	parent := model.OpsAgentSession{Title: "前台等待", Status: "interrupted", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	proc := &fakeCommandProcess{buf: &outputBuffer{}, done: make(chan struct{}), stopped: make(chan struct{})}
	t.Cleanup(proc.stop)
	s.startProcess = func(host model.SshHost, command string) (commandProcess, error) { return proc, nil }
	call := dispatchedHandlerCall(t, s, parent.ID, llmCall("call_wait", "host_exec", `{"hostId":9,"command":"sleep 1","timeoutSec":5}`))
	done := make(chan bool, 1)
	go func() {
		done <- s.execHostExec(parent.ID, &parent, context.Background(), call)
	}()
	waitFor(t, 2*time.Second, func() bool {
		var count int64
		return s.db.Model(&model.OpsAgentJob{}).Where("tool_message_id = ? AND status = ?", call.RowID, "running").Count(&count).Error == nil && count == 1
	})
	row := onlyHandlerRow(t, s, call)
	if row.Content != "" || row.Meta != metaPhaseJSON(call.ID, "dispatching", true) {
		t.Fatalf("命令尚未返回时工具行不应有输出: %q / %s", row.Content, row.Meta)
	}
	_, _ = proc.buf.Write([]byte("done\n"))
	close(proc.done)
	if stop := <-done; stop {
		t.Fatal("命令正常完成不应终止会话")
	}
	var jobs int64
	if err := s.db.Model(&model.OpsAgentJob{}).Where("tool_message_id = ?", call.RowID).Count(&jobs).Error; err != nil || jobs != 0 {
		t.Fatalf("前台结果写回后应删除任务行: count=%d err=%v", jobs, err)
	}
	row = onlyHandlerRow(t, s, call)
	if !strings.Contains(row.Content, "done") || strings.Contains(row.Content, "命令执行中") {
		t.Fatalf("完成后的工具行输出不符: %s", row.Content)
	}
}

func TestHostExecResultWriteFailureKeepsCompletedJob(t *testing.T) {
	s := newBackgroundTestService(t)
	parent := model.OpsAgentSession{Status: "running", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	mustHost(t, s, 9, "test-host")
	call := dispatchedHandlerCall(t, s, parent.ID, llmCall("once", "host_exec", `{"hostId":9,"command":"echo done"}`))
	rejectHandlerResult(t, s, call)
	starts := 0
	s.startProcess = func(model.SshHost, string) (commandProcess, error) {
		starts++
		return newFakeCommandProcess(0, "done", 0), nil
	}
	if !s.execHostExec(parent.ID, &parent, context.Background(), call) || starts != 1 {
		t.Fatalf("结果落库失败必须停止，命令只能启动一次: starts=%d", starts)
	}
	var job model.OpsAgentJob
	if err := s.db.Where("tool_message_id = ?", call.RowID).First(&job).Error; err != nil || job.Background ||
		job.Status != "completed" || job.Output != "done" || job.ToolCallID != call.ID {
		t.Fatalf("回写失败不能丢失前台执行证据: job=%+v err=%v", job, err)
	}
	row := onlyHandlerRow(t, s, call)
	if row.Meta != metaPhaseJSON(call.ID, "dispatching", true) || row.Content != "" {
		t.Fatalf("回写失败不能变成未执行或虚构结果: %+v", row)
	}
	if err := s.dispatchCall(call); err == nil {
		t.Fatal("已执行的调用不能再次领取")
	}
}

func TestAwaitResultWriteFailureKeepsNotification(t *testing.T) {
	s := newBackgroundTestService(t)
	parent := model.OpsAgentSession{Status: "running", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	job := model.OpsAgentJob{SessionID: parent.ID, Kind: "command", Background: true, Status: "completed", Output: "done"}
	if err := s.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	call := dispatchedHandlerCall(t, s, parent.ID, llmCall("wait", "await", `{}`))
	rejectHandlerResult(t, s, call)
	if !s.execAwait(parent.ID, &parent, context.Background(), call) {
		t.Fatal("等待结果回写失败不能继续会话")
	}
	if row := onlyHandlerRow(t, s, call); row.Meta != metaPhaseJSON(call.ID, "dispatching", true) {
		t.Fatalf("等待回写失败不能丢失分派状态: %+v", row)
	}
	if n := s.drainCommandNotices(parent.ID); n != 1 {
		t.Fatalf("等待结果未持久化不能吞掉完成通知: count=%d", n)
	}
}

// host_exec 超过前台等待后转后台（不终止），await 能拿到最终输出，且不会重复通知。
func TestHostExecBackgroundThenAwait(t *testing.T) {
	s := newBackgroundTestService(t)
	mustHost(t, s, 7, "web-01")
	parent := model.OpsAgentSession{Title: "后台命令", Status: "interrupted", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	s.startProcess = func(host model.SshHost, command string) (commandProcess, error) {
		if host.ID != 7 || command != "echo hello" {
			t.Fatalf("启动参数不符: host=%d cmd=%q", host.ID, command)
		}
		return newFakeCommandProcess(1800*time.Millisecond, "hello\n", 0), nil
	}
	call := dispatchedHandlerCall(t, s, parent.ID, llmCall("call_host_exec", "host_exec", `{"hostId":7,"command":"echo hello","timeoutSec":1}`))
	if stop := s.execHostExec(parent.ID, &parent, context.Background(), call); stop {
		t.Fatal("转后台不应终止会话")
	}
	var toolRow model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND tool_name = ?", parent.ID, "host_exec").First(&toolRow).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolRow.Content, "已转后台") || !strings.Contains(toolRow.Content, "执行超过 1 秒") ||
		!strings.Contains(toolRow.Meta, `"job"`) {
		t.Fatalf("host_exec 未返回后台回执: %s / %s", toolRow.Content, toolRow.Meta)
	}
	var job model.OpsAgentJob
	if err := s.db.Where("session_id = ?", parent.ID).First(&job).Error; err != nil {
		t.Fatalf("未登记后台任务: %v", err)
	}
	if !job.Background || job.Status != "running" || job.ToolMessageID != call.RowID || job.ToolCallID != call.ID {
		t.Fatalf("后台任务状态不符: %+v", job)
	}
	awaitCall := dispatchedHandlerCall(t, s, parent.ID, llmCall("call_await", "await", mustJSONTest(map[string]any{
		"targets": []string{fmt.Sprintf("cmd:%d", job.ID)}, "timeoutSec": 6,
	})))
	if stop := s.execAwait(parent.ID, &parent, context.Background(), awaitCall); stop {
		t.Fatal("await 正常返回不应终止会话")
	}
	var awaitRow model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND tool_name = ?", parent.ID, "await").First(&awaitRow).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(awaitRow.Content, "后台任务等待完成") || !strings.Contains(awaitRow.Content, "hello") {
		t.Fatalf("await 未返回命令输出: %s", awaitRow.Content)
	}
	waitFor(t, 3*time.Second, func() bool {
		var row model.OpsAgentJob
		return s.db.First(&row, job.ID).Error == nil && row.Status == "completed" && row.NotifiedAt != nil
	})
	if err := s.db.First(&toolRow, toolRow.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolRow.Content, "后台命令已完成") || !strings.Contains(toolRow.Content, "hello") {
		t.Fatalf("后台完成未回写工具行: %s", toolRow.Content)
	}
	if n := s.drainCommandNotices(parent.ID); n != 0 {
		t.Fatalf("await 已领取结果，不应再发完成通知，实际 %d", n)
	}
	jobs := s.ListJobs(parent.ID)
	if len(jobs) != 1 || jobs[0].Status != "completed" || !jobs[0].Background {
		t.Fatalf("后台任务列表不符: %+v", jobs)
	}
}

// 运行中的后台命令应周期性把尾部输出写回数据库，面板重启后仍能按 cmd ID 读回。
func TestRunningCommandOutputPersisted(t *testing.T) {
	s := newBackgroundTestService(t)
	s.jobOutputPersist = 10 * time.Millisecond
	sess := mustSession(t, s, "输出落库", "running")
	row := model.OpsAgentJob{SessionID: sess.ID, Kind: "command", HostID: 7, HostName: "web-01", Command: "make build", Status: "running", StartedAt: time.Now()}
	if err := s.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	buf := &outputBuffer{}
	_, _ = buf.Write([]byte("first-line\n"))
	job := &commandJob{svc: s, proc: &fakeCommandProcess{buf: buf}, done: make(chan struct{}), row: row}
	go s.persistCommandOutputLoop(job)
	waitFor(t, 2*time.Second, func() bool {
		var got model.OpsAgentJob
		return s.db.First(&got, row.ID).Error == nil && strings.Contains(got.Output, "first-line")
	})
	_, _ = buf.Write([]byte("second-line\n"))
	waitFor(t, 2*time.Second, func() bool {
		var got model.OpsAgentJob
		return s.db.First(&got, row.ID).Error == nil && strings.Contains(got.Output, "first-line") && strings.Contains(got.Output, "second-line")
	})
	close(job.done)
}

// cancel 应把运行中的后台命令置为 cancelled 并终止进程，工具行同步更新。
func TestCancelBackgroundJob(t *testing.T) {
	s := newBackgroundTestService(t)
	mustHost(t, s, 8, "web-02")
	parent := model.OpsAgentSession{Title: "终止命令", Status: "interrupted", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	s.startProcess = func(host model.SshHost, command string) (commandProcess, error) {
		return newFakeCommandProcess(10*time.Second, "should not finish\n", 0), nil
	}
	call := dispatchedHandlerCall(t, s, parent.ID, llmCall("call_host_exec", "host_exec", `{"hostId":8,"command":"sleep 100","timeoutSec":1}`))
	if stop := s.execHostExec(parent.ID, &parent, context.Background(), call); stop {
		t.Fatal("转后台不应终止会话")
	}
	var job model.OpsAgentJob
	if err := s.db.Where("session_id = ?", parent.ID).First(&job).Error; err != nil {
		t.Fatal(err)
	}
	live := s.commandJob(job.ID)
	if live == nil {
		t.Fatal("后台任务未登记运行句柄")
	}
	text := s.toolCancel(&parent, map[string]any{"targets": []any{fmt.Sprintf("cmd:%d", job.ID)}})
	if !strings.Contains(text, "已终止") || !strings.Contains(text, "cmd:") {
		t.Fatalf("cancel 结果不符: %s", text)
	}
	waitFor(t, 2*time.Second, func() bool {
		var row model.OpsAgentJob
		return s.db.First(&row, job.ID).Error == nil && row.Status == "cancelled"
	})
	var toolRow model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND tool_name = ?", parent.ID, "host_exec").First(&toolRow).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolRow.Content, "后台命令已终止") {
		t.Fatalf("工具行未同步终止状态: %s", toolRow.Content)
	}
	// 取消返回时 runCommandJob 才刚被唤醒：它还要走完 finish（终态落库、工具行回写、
	// 广播/清理），done 关闭才算收尾。不等它，测试结束关库/清临时目录会和这些 SQLite
	// 写入赛跑（CI 上偶发 TempDir RemoveAll: directory not empty + database is closed）。
	select {
	case <-live.done:
	case <-time.After(2 * time.Second):
		t.Fatal("后台任务取消后未在 2s 内收尾")
	}
}

// 完成通知只领取一次；await 之外的任务应主动落一条 <command_notification>。
func TestDrainCommandNoticesOnce(t *testing.T) {
	s := newBackgroundTestService(t)
	parent := model.OpsAgentSession{Title: "通知", Status: "running", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	job := model.OpsAgentJob{
		SessionID: parent.ID, Kind: "command", HostID: 1, HostName: "web", Command: "id",
		Status: "completed", Background: true, Output: "uid=0(root)\n", StartedAt: now.Add(-time.Second), FinishedAt: &now,
	}
	if err := s.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	// 省略 targets 的 await 应包含「已结束但通知还没送达」的任务，避免模型决定等待与命令结束只差毫秒时空手返回。
	if targets := s.awaitableBackgroundTargets(parent.ID); len(targets) != 1 || targets[0].Kind != "command" {
		t.Fatalf("await 默认目标应包含未通知的已完成命令: %+v", targets)
	}
	if n := s.drainCommandNotices(parent.ID); n != 1 {
		t.Fatalf("第一次领取通知数=%d，期望 1", n)
	}
	if n := s.drainCommandNotices(parent.ID); n != 0 {
		t.Fatalf("重复领取通知数=%d，期望 0", n)
	}
	var event model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = ?", parent.ID, "event").First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(event.Content, "<command_notification") || !strings.Contains(event.Content, "uid=0(root)") {
		t.Fatalf("通知内容不符: %s", event.Content)
	}
}

// 轮次收尾提醒必须同时列出命令与子代理，并明确 await/cancel 二选一。
func TestPendingBackgroundTasksNudge(t *testing.T) {
	s := newBackgroundTestService(t)
	parent := model.OpsAgentSession{Title: "父会话", Status: "running", Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&model.OpsAgentJob{
		SessionID: parent.ID, Kind: "command", HostID: 1, HostName: "web", Command: "sleep 300",
		Status: "running", Background: true, StartedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	pid := parent.ID
	if err := s.db.Create(&model.OpsAgentSession{
		Title: "子代理: 慢任务", Source: "subagent", Status: "running", DefenseMode: ModeObserve, ParentID: &pid,
	}).Error; err != nil {
		t.Fatal(err)
	}
	pending := s.pendingBackgroundTasks(parent.ID)
	if len(pending) != 2 {
		t.Fatalf("待处理后台任务数=%d，期望 2: %+v", len(pending), pending)
	}
	text := formatBackgroundNudge(pending)
	for _, want := range []string{"<background_notice>", "cmd:", "sub:", "await", "cancel", "不能直接结束"} {
		if !strings.Contains(text, want) {
			t.Fatalf("提醒缺少 %q:\n%s", want, text)
		}
	}
}

func TestParseBackgroundTargets(t *testing.T) {
	targets, err := parseBackgroundTargets([]string{"cmd:12", "subagent:34", "command:12", " "})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || targets[0].Kind != "command" || targets[0].ID != 12 ||
		targets[1].Kind != "subagent" || targets[1].ID != 34 {
		t.Fatalf("目标解析不符: %+v", targets)
	}
	for _, bad := range []string{"12", "cmd:x", "foo:1"} {
		if _, err := parseBackgroundTargets([]string{bad}); err == nil {
			t.Fatalf("非法目标 %q 应报错", bad)
		}
	}
}
