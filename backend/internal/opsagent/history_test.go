package opsagent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

func metaOf(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// 历史投影：每个声明的 callId 恰好一个结果；夹在旧批次里的用户消息整批之后保留。
func TestProjectToolHistoryPairsEveryCallOnce(t *testing.T) {
	assistant := func(content string, calls ...llm.ToolCall) model.OpsAgentMessage {
		return model.OpsAgentMessage{Role: "assistant", Content: content, Meta: metaToolCallsJSON(calls)}
	}
	tool := func(id, name, content, meta string) model.OpsAgentMessage {
		return model.OpsAgentMessage{Role: "tool", ToolName: name, Content: content, Meta: meta}
	}
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "开始"},
		assistant("执行两个操作", llmCall("c1", "site_admin", `{}`), llmCall("c2", "host_admin", `{}`)),
		tool("c1", "site_admin", `{"ok":true}`, metaToolJSON("c1")),
		{Role: "user", Content: "中途插话"}, // 旧数据可能夹在批次中
		tool("c2", "host_admin", "等待用户确认该操作…", metaPhaseJSON("c2", "approval", true)),
		{Role: "tool", ToolName: "orphan", Content: "无声明者", Meta: metaToolJSON("c9")},
		assistant("收尾"),
	}
	out := projectToolHistory(rows)
	var got []string
	for _, r := range out {
		got = append(got, r.Role+":"+r.Content)
	}
	want := []string{
		"user:开始",
		"assistant:执行两个操作",
		"tool:" + `{"ok":true}`,
		"tool:" + i18n.L("opsagent.history_not_dispatched", nil),
		"user:中途插话",
		"assistant:收尾",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("投影顺序/配对错误:\n got=%v\nwant=%v", got, want)
	}
	if len(metaToolCalls(out[1].Meta)) != 2 {
		t.Fatal("assistant 声明丢失")
	}
}

// 两个互相矛盾的终态不能任选一个，必须标未知。
func TestProjectToolHistoryConflictingResultsBecomeUnknown(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "write_file", `{}`)})},
		{Role: "tool", ToolName: "write_file", Content: "已写 A", Meta: metaToolJSON("c1")},
		{Role: "tool", ToolName: "write_file", Content: "已写 B", Meta: metaToolJSON("c1")},
		{Role: "assistant", Content: "done"},
	}
	out := projectToolHistory(rows)
	if out[1].Content != i18n.L("opsagent.history_unknown", nil) {
		t.Fatalf("冲突结果应标未知，实际 %q", out[1].Content)
	}
}

// 恢复按持久化证据结算：未分派≠未执行；运行中的任务不能抢先定稿。
func TestSettleToolBatchUsesEvidence(t *testing.T) {
	s := &Service{db: testDB(t)} //nolint:staticcheck // 结算只用 db
	sess := mustSession(t, s, "结算", "interrupted")
	row := func(meta string) *model.OpsAgentMessage {
		r := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "host_exec", Meta: meta}
		if err := s.db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
		return r
	}
	declared := row(metaPhaseJSON("c1", "declared", false))
	approval := row(metaPhaseJSON("c2", "approval", true))
	noise := row(metaPhaseJSON("c3", "dispatching", true))
	ask := row(metaOf(map[string]any{"callId": "c4", "ask": map[string]any{"questions": []any{}}, "pending": true, "phase": "dispatching"}))

	done := row(metaPhaseJSON("c5", "dispatching", true))
	jobDone := &model.OpsAgentJob{SessionID: sess.ID, Kind: "command", Status: "completed", Output: "磁盘正常", ToolMessageID: done.ID}
	if err := s.db.Create(jobDone).Error; err != nil {
		t.Fatal(err)
	}
	running := row(metaPhaseJSON("c6", "dispatching", true))
	jobRunning := &model.OpsAgentJob{SessionID: sess.ID, Kind: "command", Status: "running", Background: true, ToolMessageID: running.ID}
	if err := s.db.Create(jobRunning).Error; err != nil {
		t.Fatal(err)
	}
	active := row(metaOf(map[string]any{"callId": "c7", "pending": true, "pendingActive": true, "phase": "dispatching"}))
	child := model.OpsAgentSession{Title: "子代理", Status: "idle", Source: "subagent", DefenseMode: ModeObserve, Result: "检查完成"}
	if err := s.db.Create(&child).Error; err != nil {
		t.Fatal(err)
	}
	sub := row(metaOf(map[string]any{"callId": "c8", "pending": true, "phase": "dispatching",
		"subagent": map[string]any{"sessionId": child.ID, "status": "completed"}}))

	if err := s.settleToolBatch(sess.ID, 0); err != nil {
		t.Fatalf("结算失败: %v", err)
	}
	reload := func(id uint) model.OpsAgentMessage {
		var r model.OpsAgentMessage
		if err := s.db.First(&r, id).Error; err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got := reload(declared.ID).Content; got != i18n.L("opsagent.history_not_dispatched", nil) {
		t.Fatalf("declared 应记为未执行，实际 %q", got)
	}
	if got := reload(approval.ID).Content; got != i18n.L("opsagent.history_not_dispatched", nil) {
		t.Fatalf("approval 未领取应记为未执行，实际 %q", got)
	}
	if got := reload(noise.ID).Content; got != i18n.L("opsagent.history_unknown", nil) {
		t.Fatalf("无证据的已分派应为未知，实际 %q", got)
	}
	if got := reload(ask.ID).Content; got != i18n.L("opsagent.history_unanswered", nil) {
		t.Fatalf("未回答提问应为 unanswered，实际 %q", got)
	}
	if got := reload(done.ID).Content; !strings.Contains(got, "磁盘正常") {
		t.Fatalf("应恢复真实输出，实际 %q", got)
	}
	if got := reload(running.ID).Content; got != "" {
		t.Fatalf("运行中的任务不应被定稿，实际 %q", got)
	}
	if got := reload(active.ID).Content; got != "" {
		t.Fatalf("后台回执行不能收尾，实际 %q", got)
	}
	if got := reload(sub.ID).Content; !strings.Contains(got, "检查完成") {
		t.Fatalf("子代理终态应写入报告，实际 %q", got)
	}
	var fg int64
	s.db.Model(&model.OpsAgentJob{}).Where("id = ?", jobDone.ID).Count(&fg)
	if fg != 0 {
		t.Fatal("前台任务写回后应删除任务行")
	}
	if err := s.db.First(&model.OpsAgentJob{}, jobRunning.ID).Error; err != nil {
		t.Fatal("后台运行任务不应被删除")
	}
}

// 启动恢复不能把进程消失说成命令已终止。
func TestRecoverToolHistoryKeepsTargetStateUnknown(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess := mustSession(t, s, "恢复", "running")
	s.db.Model(sess).Update("status", "running")
	if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant", Content: "半截", Meta: metaStreamingJSON()}).Error; err != nil {
		t.Fatal(err)
	}
	row := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "host_exec", Meta: metaPhaseJSON("c1", "dispatching", true)}
	if err := s.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	job := &model.OpsAgentJob{SessionID: sess.ID, Kind: "command", Status: "running", Background: true, Output: "building...\n", ToolMessageID: row.ID}
	if err := s.db.Create(job).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.recoverToolHistory(); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	var cur model.OpsAgentSession
	s.db.First(&cur, sess.ID)
	if cur.Status != "interrupted" {
		t.Fatalf("会话应中断，实际 %s", cur.Status)
	}
	var streamed model.OpsAgentMessage
	s.db.Where("session_id = ? AND role = ?", sess.ID, "assistant").First(&streamed)
	if streamed.Meta != "" {
		t.Fatalf("流式标记应清除，实际 %s", streamed.Meta)
	}
	var got model.OpsAgentMessage
	s.db.First(&got, row.ID)
	if !strings.Contains(got.Content, "【后台命令已中断】") || !strings.Contains(got.Content, "building...") {
		t.Fatalf("中断回执应保留状态未知说明与中断前输出，实际 %q", got.Content)
	}
	var jobNow model.OpsAgentJob
	if err := s.db.First(&jobNow, job.ID).Error; err != nil || jobNow.Status != "interrupted" {
		t.Fatalf("任务应标中断并保留列表: %+v %v", jobNow, err)
	}
}

// 面板重启后：运行中任务标中断，但落库的尾部输出保留并结算到工具行。
func TestRecoverToolHistoryKeepsPersistedOutput(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess := mustSession(t, s, "重启恢复", "running")
	row := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "host_exec",
		Content: "已转后台", Meta: metaOf(map[string]any{"callId": "c1", "pending": true, "pendingActive": true, "phase": "dispatching"})}
	if err := s.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	job := &model.OpsAgentJob{SessionID: sess.ID, Kind: "command", Status: "running", Background: true,
		Command: "make build", Output: "compiling pkg/a\ncompiling pkg/b\n", ToolMessageID: row.ID}
	if err := s.db.Create(job).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.recoverToolHistory(); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	var jobNow model.OpsAgentJob
	if err := s.db.First(&jobNow, job.ID).Error; err != nil || jobNow.Status != "interrupted" || !strings.Contains(jobNow.Output, "compiling pkg/b") {
		t.Fatalf("中断后应保留落库输出: %+v %v", jobNow, err)
	}
	var got model.OpsAgentMessage
	if err := s.db.First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Content, "【后台命令已中断】") || !strings.Contains(got.Content, "compiling pkg/a") || !strings.Contains(got.Content, "compiling pkg/b") {
		t.Fatalf("工具行应结算为中断并带重启前输出，实际 %q", got.Content)
	}
	if metaBool(got.Meta, "pendingActive") {
		t.Fatalf("已中断任务不应继续占用 pendingActive: %s", got.Meta)
	}
}

// 分叉：摘要 toId 与 ToolBatchID 必须指向副本，运行中回执变静态。
func TestForkRemapsReferencesAndFreezesReceipts(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	src := mustSession(t, s, "源会话", "idle")
	user := seedMessage(t, s, src.ID, "user", "开始")
	assistant := &model.OpsAgentMessage{SessionID: src.ID, Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "read_file", `{"path":"/x"}`)})}
	if err := s.db.Create(assistant).Error; err != nil {
		t.Fatal(err)
	}
	tool := &model.OpsAgentMessage{SessionID: src.ID, Role: "tool", ToolName: "read_file", Content: "文件内容", Meta: metaToolJSON("c1"), ToolBatchID: assistant.ID}
	if err := s.db.Create(tool).Error; err != nil {
		t.Fatal(err)
	}
	receipt := &model.OpsAgentMessage{SessionID: src.ID, Role: "tool", ToolName: "host_exec", Content: "命令已转后台",
		Meta: metaOf(map[string]any{"callId": "c2", "pending": true, "pendingActive": true, "job": map[string]any{"id": 7}})}
	if err := s.db.Create(receipt).Error; err != nil {
		t.Fatal(err)
	}
	summary := &model.OpsAgentMessage{SessionID: src.ID, Role: "summary", Content: "早期摘要", Meta: fmt.Sprintf(`{"toId":%d,"count":2}`, tool.ID)}
	if err := s.db.Create(summary).Error; err != nil {
		t.Fatal(err)
	}
	dst, err := s.ForkSession(src.ID, summary.ID, "分叉")
	if err != nil {
		t.Fatalf("分叉失败: %v", err)
	}
	var rows []model.OpsAgentMessage
	s.db.Where("session_id = ?", dst.ID).Order("id asc").Find(&rows)
	if len(rows) != 5 {
		t.Fatalf("分叉消息数 = %d, 期望 5: %+v", len(rows), rows)
	}
	var newAssistant, newTool, newReceipt, newSummary *model.OpsAgentMessage
	for i := range rows {
		switch {
		case rows[i].Role == "assistant":
			newAssistant = &rows[i]
		case rows[i].Role == "tool" && rows[i].ToolName == "read_file":
			newTool = &rows[i]
		case rows[i].Role == "tool" && rows[i].ToolName == "host_exec":
			newReceipt = &rows[i]
		case rows[i].Role == "summary":
			newSummary = &rows[i]
		}
	}
	if newAssistant == nil || newTool == nil || newReceipt == nil || newSummary == nil {
		t.Fatalf("副本缺行: %+v", rows)
	}
	if newTool.ToolBatchID != newAssistant.ID || newTool.ToolBatchID == assistant.ID {
		t.Fatalf("批次归属未重映射: %d (旧 %d)", newTool.ToolBatchID, assistant.ID)
	}
	var cover summaryCoverage
	if err := json.Unmarshal([]byte(newSummary.Meta), &cover); err != nil || cover.ToID != newTool.ID {
		t.Fatalf("摘要 toId 未重映射: %s (新工具行 %d)", newSummary.Meta, newTool.ID)
	}
	if metaBool(newReceipt.Meta, "pending") || metaBool(newReceipt.Meta, "pendingActive") {
		t.Fatalf("分叉不应保留实时等待标记: %s", newReceipt.Meta)
	}
	if !strings.Contains(newReceipt.Content, fmt.Sprint(src.ID)) || !strings.Contains(newReceipt.Content, "命令已转后台") {
		t.Fatalf("回执应说明源会话并保留快照: %q", newReceipt.Content)
	}
	if len(user.Content) == 0 {
		t.Fatal("用户消息丢失")
	}
}

// 切点只能在整批结果之后；声明行和中途结果都不行。
func TestValidateCutPointRejectsPartialBatch(t *testing.T) {
	s := &Service{db: testDB(t)}
	sess := mustSession(t, s, "切点", "idle")
	assistant := &model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant",
		Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "site_admin", `{}`), llmCall("c2", "host_admin", `{}`)})}
	if err := s.db.Create(assistant).Error; err != nil {
		t.Fatal(err)
	}
	first := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "site_admin", Content: "ok", Meta: metaToolJSON("c1"), ToolBatchID: assistant.ID}
	second := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "host_admin", Content: "ok", Meta: metaToolJSON("c2"), ToolBatchID: assistant.ID}
	if err := s.db.Create(first).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(second).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.validateCutPoint(sess.ID, assistant); err == nil {
		t.Fatal("声明行不能作为切点")
	}
	if err := s.validateCutPoint(sess.ID, first); err == nil {
		t.Fatal("批次中途不能作为切点")
	}
	if err := s.validateCutPoint(sess.ID, second); err != nil {
		t.Fatalf("最后一个结果之后应允许切点: %v", err)
	}
}

// 端到端：压缩后真正发给模型的请求仍包含最近的用户限制与工具结果。
func TestCompactedRequestKeepsRecentInstructions(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		if strings.Contains(body, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			// 摘要是只带一条 user 消息的流式请求；对话请求首条是 system。
			content := "好的"
			if !strings.Contains(body, `"role":"system"`) {
				content = "摘要：早期旧消息已归档"
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", content)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"摘要：早期旧消息已归档"}}]}`)
	}))
	defer srv.Close()

	s := newLongRunTestService(t, srv.URL, nil)
	sess, err := s.CreateSession("压缩验收", "manual", nil, "user", "开始", ModeObserve)
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	for i := 0; i < 430; i++ {
		if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: fmt.Sprintf("旧消息%d 的内容", i)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant",
		Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("recent", "read_file", `{}`)})}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "read_file",
		Content: "最近工具结果：磁盘使用率 42%", Meta: metaToolJSON("recent")}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: "只检查，不修改"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.StartRunner(sess); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool { return x.Status != "running" && x.Status != "waiting_confirm" }, 10*time.Second)

	mu.Lock()
	defer mu.Unlock()
	var chat string
	for _, req := range requests {
		if strings.Contains(req, `"stream":true`) {
			chat = req
		}
	}
	if chat == "" {
		t.Fatalf("未捕获到对话请求，共 %d 次: %v", len(requests), requests)
	}
	for _, marker := range []string{"只检查，不修改", "最近工具结果：磁盘使用率 42%"} {
		if !strings.Contains(chat, marker) {
			t.Fatalf("压缩后模型请求丢失 %q: %s", marker, chat)
		}
	}
	if strings.Contains(chat, "旧消息3 的内容") {
		t.Fatalf("已摘要原文不应原样重复发送: %s", chat)
	}
	if !strings.Contains(chat, "摘要：早期旧消息已归档") {
		t.Fatalf("摘要未进入请求: %s", chat)
	}
}
