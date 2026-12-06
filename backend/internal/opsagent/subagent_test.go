package opsagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
		Arguments: `{"description":"检查知识库","prompt":"检索 nginx 相关知识并给出结论","subagent_type":"general-purpose"}`,
	}
	if stop := s.execSubAgent(parent.ID, &parent, context.Background(), call); stop {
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
	if child.SubAgentType != SubAgentGeneral || child.Status != "idle" {
		t.Fatalf("子会话字段不符: %+v", child)
	}
	var childMsgs []model.OpsAgentMessage
	db.Where("session_id = ?", child.ID).Order("id asc").Find(&childMsgs)
	if len(childMsgs) != 4 { // user + assistant(tool call) + tool + assistant(final)
		t.Fatalf("子会话消息数不符: %d", len(childMsgs))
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
