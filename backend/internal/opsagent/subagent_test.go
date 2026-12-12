package opsagent

import (
	"context"
	"encoding/json"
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
)

// 用假的 OpenAI 兼容服务验证子代理完整链路：模型→kb_search→工具结果→最终报告→父工具卡。
func TestSubAgentEndToEnd(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		n := atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{
				"choices":[{"message":{"role":"assistant","content":"","tool_calls":[
					{"id":"c1","type":"function","function":{"name":"kb_search","arguments":"{\"query\":\"nginx\"}"}}
				]}}],
				"usage":{"total_tokens":15}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"role":"assistant","content":"结论：知识库可正常检索。"}}],
			"usage":{"total_tokens":20}
		}`))
	}))
	defer server.Close()

	db := testDB(t)
	cfgJSON, _ := json.Marshal(map[string]any{"baseURL": server.URL, "model": "test-model", "contextTokens": 300000})
	if err := db.Create(&model.Setting{Key: "opsagent.llm", Value: string(cfgJSON)}).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db, reg: mcp.NewRegistry(), llm: llm.NewClient(), runs: map[uint]*sessionRun{}}
	parent := model.OpsAgentSession{Title: "父会话", Status: "running", Source: "manual", DefenseMode: ModeObserve}
	if err := db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	call := llm.ToolCall{
		ID: "sub-call-1", Name: "subagent",
		Arguments: `{"description":"检查知识库","prompt":"检索 nginx 相关知识并给出结论","subagent_type":"general-purpose","run_in_background":false}`,
	}
	registered := testRegisteredCall(t, s, parent.ID, call)
	if err := s.dispatchCall(registered); err != nil {
		t.Fatal(err)
	}
	if stop := s.execSubAgent(parent.ID, &parent, context.Background(), registered); stop {
		t.Fatal("子代理正常完成不应终止父会话")
	}
	var row model.OpsAgentMessage
	if err := db.Where("session_id = ? AND tool_name = ?", parent.ID, "subagent").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row.Meta, `"pending":true`) || !strings.Contains(row.Meta, `"status":"completed"`) {
		t.Fatalf("父工具行状态不符: %s", row.Meta)
	}
	if !strings.Contains(row.Content, "结论：知识库可正常检索") {
		t.Fatalf("父工具行缺少子代理报告: %s", row.Content)
	}
	var child model.OpsAgentSession
	if err := db.Where("parent_id = ?", parent.ID).First(&child).Error; err != nil {
		t.Fatalf("未创建子会话: %v", err)
	}
	if child.SubAgentType != SubAgentGeneral || child.Status != "idle" || child.ParentToolMessageID != registered.RowID || row.ID != registered.RowID {
		t.Fatalf("子会话字段不符: %+v", child)
	}
	var childMsgs []model.OpsAgentMessage
	db.Where("session_id = ?", child.ID).Order("id asc").Find(&childMsgs)
	if len(childMsgs) != 4 { // user + assistant(tool call) + tool + assistant(final)
		t.Fatalf("子会话消息数不符: %d", len(childMsgs))
	}
	if childMsgs[1].Role != "assistant" || childMsgs[2].ToolBatchID != childMsgs[1].ID || childMsgs[2].ToolName != "kb_search" || childMsgs[2].Meta != metaToolJSON("c1") {
		t.Fatalf("子会话的工具行没有在原批次定稿: %+v", childMsgs)
	}
	if !strings.Contains(childMsgs[len(childMsgs)-1].Content, "结论：知识库可正常检索") {
		t.Fatalf("子会话最终回答不符: %s", childMsgs[len(childMsgs)-1].Content)
	}
	// 子会话不出现在会话列表、不计入运行数
	list, total := s.ListSessions(20, 0, "")
	if total != 1 || len(list) != 1 || list[0].ID != parent.ID {
		t.Fatalf("子会话不应出现在列表: total=%d list=%+v", total, list)
	}
	// 删除父会话级联删除子会话
	s.db.Model(&parent).Update("status", "idle")
	if err := s.DeleteSession(parent.ID); err != nil {
		t.Fatal(err)
	}
	var n int64
	db.Model(&model.OpsAgentSession{}).Where("id = ?", child.ID).Count(&n)
	if n != 0 {
		t.Fatal("父会话删除后子会话仍存在")
	}
}

// 后台子代理：父轮次结束时不能直接收尾（插入 background_notice），模型 await 后拿到报告。
func TestSubAgentBackgroundNudgeAndAwait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		dialog := strings.Builder{}
		system := ""
		for _, m := range body.Messages {
			if m.Role == "system" {
				system += m.Content
			} else {
				dialog.WriteString(m.Content)
				dialog.WriteString("\n")
			}
		}
		text := dialog.String()
		var msg map[string]any
		switch {
		case strings.Contains(system, "运维智能体的子代理"):
			time.Sleep(1200 * time.Millisecond)
			msg = map[string]any{"role": "assistant", "content": "子报告：后台检查完成，一切正常。"}
		case strings.Contains(text, "后台任务等待完成"):
			msg = map[string]any{"role": "assistant", "content": "已收到子代理结果：一切正常。"}
		case strings.Contains(text, "<background_notice>"):
			msg = map[string]any{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
				"id": "call_await", "type": "function",
				"function": map[string]any{"name": "await", "arguments": `{"timeoutSec":6}`},
			}}}
		case strings.Contains(text, "【子代理已后台启动】"):
			msg = map[string]any{"role": "assistant", "content": "已派发后台子代理，等待通知。"}
		default:
			msg = map[string]any{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
				"id": "call_bg_sub", "type": "function",
				"function": map[string]any{"name": "subagent", "arguments": mustJSONTest(map[string]any{
					"description": "后台检查应用", "prompt": "检查应用是否正常并给结论",
					"subagent_type": "Explore", "run_in_background": true,
				})},
			}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": msg}},
			"usage":   map[string]any{"total_tokens": 20},
		})
	}))
	defer server.Close()

	db := testDBFile(t) // runner/子代理 goroutine 与测试轮询并发读写，用文件库避免 :memory: 多连接多库
	cfgJSON, _ := json.Marshal(map[string]any{"baseURL": server.URL, "model": "test-model", "contextTokens": 300000})
	if err := db.Create(&model.Setting{Key: "opsagent.llm", Value: string(cfgJSON)}).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db, reg: mcp.NewRegistry(), llm: llm.NewClient(), runs: map[uint]*sessionRun{}}
	parent := model.OpsAgentSession{Title: "后台子代理", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	if err := db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	s.addMessage(parent.ID, "user", "请派发一个子代理检查应用，然后等它完成。", "", "", "")
	if err := s.StartRunner(&parent); err != nil {
		t.Fatal(err)
	}

	// 父轮次结束时子代理仍在跑：系统插入 background_notice，模型随即 await，最终拿到报告。
	waitFor(t, 8*time.Second, func() bool {
		var sess model.OpsAgentSession
		if db.First(&sess, parent.ID).Error != nil {
			return false
		}
		var n int64
		db.Model(&model.OpsAgentMessage{}).
			Where("session_id = ? AND role = ? AND content LIKE ?", parent.ID, "assistant", "%已收到子代理结果%").
			Count(&n)
		return sess.Status == "idle" && n > 0
	})

	var nudge model.OpsAgentMessage
	if err := db.Where("session_id = ? AND role = ? AND meta LIKE ?", parent.ID, "event", `%"backgroundNotice":true%`).
		First(&nudge).Error; err != nil {
		t.Fatalf("父会话没有收到后台任务提醒: %v", err)
	}
	if !strings.Contains(nudge.Content, "<background_notice>") || !strings.Contains(nudge.Content, "sub:") {
		t.Fatalf("提醒内容不符: %s", nudge.Content)
	}
	var awaitRow model.OpsAgentMessage
	if err := db.Where("session_id = ? AND tool_name = ?", parent.ID, "await").First(&awaitRow).Error; err != nil {
		t.Fatalf("父会话没有 await 工具行: %v", err)
	}
	if strings.Contains(awaitRow.Meta, `"pending":true`) || !strings.Contains(awaitRow.Content, "一切正常") {
		t.Fatalf("await 未返回子代理报告: %s", awaitRow.Content)
	}
	var child model.OpsAgentSession
	if err := db.Where("parent_id = ?", parent.ID).First(&child).Error; err != nil {
		t.Fatalf("未创建子会话: %v", err)
	}
	if child.Result == "" || child.ParentNotifiedAt == nil {
		t.Fatalf("子代理结果/通知标记未落库: %+v", child)
	}
	var toolRow model.OpsAgentMessage
	if err := db.Where("session_id = ? AND tool_name = ?", parent.ID, "subagent").First(&toolRow).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(toolRow.Meta, `"pending":true`) || !strings.Contains(toolRow.Meta, `"status":"completed"`) ||
		child.ParentToolMessageID != toolRow.ID || !strings.Contains(toolRow.Content, child.Result) {
		t.Fatalf("后台报告未回写原父工具行: %+v", toolRow)
	}
	// await 已领取结果，不应再插一条 <subagent_notification> 重复通知。
	var notices int64
	db.Model(&model.OpsAgentMessage{}).
		Where("session_id = ? AND role = ? AND content LIKE ?", parent.ID, "event", "%<subagent_notification%").
		Count(&notices)
	if notices != 0 {
		t.Fatalf("await 后不应再收到重复完成通知，实际 %d 条", notices)
	}
}

func mustJSONTest(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// subagent_wait 按 sessionIds 等待指定子代理；subagent_list 能列出状态与结果摘要。
func TestSubAgentWaitAndList(t *testing.T) {
	db := testDBFile(t)
	s := &Service{db: db, reg: mcp.NewRegistry(), llm: llm.NewClient(), runs: map[uint]*sessionRun{}}
	parent := model.OpsAgentSession{Title: "等待子代理", Status: "running", Source: "manual", DefenseMode: ModeObserve}
	if err := db.Create(&parent).Error; err != nil {
		t.Fatal(err)
	}
	pid := parent.ID
	fast := model.OpsAgentSession{
		Title: "子代理: 已完成任务", Source: "subagent", Status: "idle", DefenseMode: ModeObserve,
		ParentID: &pid, SubAgentType: SubAgentExplore, Result: "报告：已完成任务一切正常。",
		SubAgentTokens: 12, SubAgentToolUses: 2, SubAgentDurationMs: 1500,
	}
	slow := model.OpsAgentSession{
		Title: "子代理: 慢任务", Source: "subagent", Status: "running", DefenseMode: ModeObserve,
		ParentID: &pid, SubAgentType: SubAgentGeneral,
	}
	if err := db.Create(&fast).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&slow).Error; err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		db.Model(&model.OpsAgentSession{}).Where("id = ?", slow.ID).Updates(map[string]any{
			"status": "idle", "result": "报告：慢任务检查通过。", "sub_agent_tokens": 20,
			"sub_agent_tool_uses": 3, "sub_agent_duration_ms": 800,
		})
	}()

	call := llm.ToolCall{
		ID: "call-wait", Name: "subagent_wait",
		Arguments: mustJSONTest(map[string]any{"sessionIds": []uint{fast.ID, slow.ID}, "timeoutSec": 3}),
	}
	registered := testRegisteredCall(t, s, parent.ID, call)
	if err := s.dispatchCall(registered); err != nil {
		t.Fatal(err)
	}
	if stop := s.execSubAgentWait(parent.ID, &parent, context.Background(), registered); stop {
		t.Fatal("正常等待不应终止会话")
	}
	var row model.OpsAgentMessage
	if err := db.Where("session_id = ? AND tool_name = ?", parent.ID, "subagent_wait").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row.Meta, `"pending":true`) {
		t.Fatalf("等待完成后不应仍是 pending: %s", row.Meta)
	}
	for _, want := range []string{"已完成任务一切正常", "慢任务检查通过", fmt.Sprintf("#%d", fast.ID), fmt.Sprintf("#%d", slow.ID)} {
		if !strings.Contains(row.Content, want) {
			t.Fatalf("等待结果缺少 %q:\n%s", want, row.Content)
		}
	}
	// 等待过的子代理不应再产生完成通知
	if s.hasPendingSubAgentNotices(parent.ID) {
		t.Fatal("subagent_wait 返回后不应还有待通知子代理")
	}

	list := s.toolSubAgentList(&parent)
	for _, want := range []string{"子代理列表", "已完成任务", "慢任务", "已完成任务一切正常"} {
		if !strings.Contains(list, want) {
			t.Fatalf("subagent_list 缺少 %q:\n%s", want, list)
		}
	}
	// 工具注册表能查到等待/列表工具（父会话可用）
	for _, name := range []string{"subagent", "subagent_wait", "subagent_list", "ask_user"} {
		if lookupTool(s, name) == nil {
			t.Fatalf("工具 %s 未注册到 unfiltered toolset", name)
		}
	}
}
