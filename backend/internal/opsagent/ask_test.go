package opsagent

import (
	"context"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}

func TestAskQuestionsValidation(t *testing.T) {
	valid := `{"questions":[
		{"question":"选择部署方式？","header":"部署方式","options":[
			{"label":"滚动更新","description":"不断服务"},
			{"label":"停机重建","description":"短暂中断"}
		]},
		{"question":"跳过哪些步骤？","header":"跳过","multiSelect":true,"options":[
			{"label":"备份","description":"跳过备份"},
			{"label":"校验","description":"跳过校验"}
		]}
	]}`
	qs, err := AskQuestionsFromArguments(valid)
	if err != nil || len(qs) != 2 || len(qs[0].Options) != 2 || !qs[1].MultiSelect {
		t.Fatalf("合法问题解析失败: %v / %+v", err, qs)
	}

	bad := []string{
		`{"questions":[]}`,
		`{"questions":[{"question":"x","options":[{"label":"a","description":""}]}]}`,
		`{"questions":[{"question":"x","options":[{"label":"a","description":""},{"label":"其他","description":""}]}]}`,
		`{"questions":[{"question":"x","options":[{"label":"a","description":""},{"label":"a","description":""}]}]}`,
	}
	for _, in := range bad {
		if _, err := AskQuestionsFromArguments(in); err == nil {
			t.Fatalf("非法问题未被拒绝: %s", in)
		}
	}
}

func TestExecAskAnswerFlow(t *testing.T) {
	db := testDBFile(t)
	s := &Service{db: db, runs: map[uint]*sessionRun{}}
	sess := model.OpsAgentSession{Title: "ask", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	if err := db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &sessionRun{cancel: cancel, confirmCh: make(chan confirmReply, 1), askCh: make(chan askReply, 1)}
	s.runs[sess.ID] = run
	call := llm.ToolCall{
		ID: "call-ask-1", Name: "ask_user",
		Arguments: `{"questions":[{"question":"选择哪种方式？","header":"方式","options":[
			{"label":"A 方案","description":"快"},
			{"label":"B 方案","description":"稳"}
		]}]}`,
	}
	done := make(chan bool, 1)
	go func() { done <- s.execAsk(sess.ID, &sess, ctx, run, call) }()

	waitFor(t, 3*time.Second, func() bool {
		var row model.OpsAgentMessage
		return db.Where("session_id = ? AND tool_name = ?", sess.ID, "ask_user").First(&row).Error == nil &&
			strings.Contains(row.Meta, `"pending":true`)
	})
	if err := s.AnswerAsk(sess.ID, "call-ask-1", "accept", map[string]string{"选择哪种方式？": "A 方案"}); err != nil {
		t.Fatalf("回答失败: %v", err)
	}
	select {
	case stop := <-done:
		if stop {
			t.Fatal("正常回答不应终止会话")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("execAsk 未返回")
	}
	var row model.OpsAgentMessage
	if err := db.Where("session_id = ? AND tool_name = ?", sess.ID, "ask_user").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(row.Content, "A 方案") || strings.Contains(row.Meta, `"pending":true`) {
		t.Fatalf("回答结果未写回: content=%q meta=%q", row.Content, row.Meta)
	}
	if !strings.Contains(row.Meta, `"answers"`) {
		t.Fatalf("meta 缺少 answers: %s", row.Meta)
	}
}

func TestSubAgentParseAndReadonlyToolset(t *testing.T) {
	args, err := parseSubAgentArgs(`{"description":"排查日志","prompt":"检查 /opt/app 的 nginx 日志并给出结论"}`)
	if err != nil || args.Type != SubAgentGeneral || args.Description != "排查日志" || !args.RunInBackground {
		t.Fatalf("默认子代理参数解析不符: %v / %+v", err, args)
	}
	if syncArgs, err := parseSubAgentArgs(`{"description":"x","prompt":"y","run_in_background":false}`); err != nil || syncArgs.RunInBackground {
		t.Fatalf("run_in_background=false 解析不符: %v / %+v", err, syncArgs)
	}
	if _, err := parseSubAgentArgs(`{"description":"x","prompt":"y","subagent_type":"Unknown"}`); err == nil {
		t.Fatal("未知子代理类型应报错")
	}
	s := &Service{db: testDB(t), reg: mcp.NewRegistry()}
	for _, typ := range []string{SubAgentGeneral, SubAgentExplore} {
		names := map[string]bool{}
		for _, tool := range s.buildSubAgentToolset(typ) {
			names[tool.Name] = true
		}
		for _, forbidden := range []string{"ask_user", "subagent", "await", "cancel", "subagent_wait", "subagent_list", "memory_save", "memory_forget", "todo_write", "host_exec"} {
			if names[forbidden] {
				t.Fatalf("%s 工具集不应包含 %s", typ, forbidden)
			}
		}
		for name := range names {
			if strings.Contains(strings.ToLower(name), "notify") {
				t.Fatalf("%s 工具集不应包含通知类工具: %s", typ, name)
			}
		}
	}
}
