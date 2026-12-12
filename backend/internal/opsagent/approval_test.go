package opsagent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

// 审批身份绑定：A 卡不能批准 B；展示参数脱敏，实际执行仍用原始参数；双击只执行一次。
func TestApprovalIdentityBindsToRenderedCard(t *testing.T) {
	var llmCalls int32
	var runs int32
	var seenTokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if atomic.AddInt32(&llmCalls, 1) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[`+
				`{"index":0,"id":"call_1","type":"function","function":{"name":"host_ban_ip","arguments":"{\"action\":\"ban\",\"token\":\"secret-one\",\"ip\":\"10.0.0.1\"}"}},`+
				`{"index":1,"id":"call_2","type":"function","function":{"name":"host_ban_ip","arguments":"{\"action\":\"ban\",\"token\":\"secret-two\",\"ip\":\"10.0.0.2\"}"}}`+
				`]}}]}`+"\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"已完成\"}}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	reg := mcp.NewRegistry()
	if err := reg.Register(&mcp.Tool{Name: "host_ban_ip", Mutating: true, Handler: func(args map[string]any) (string, error) {
		atomic.AddInt32(&runs, 1)
		token, _ := args["token"].(string)
		seenTokens = append(seenTokens, token)
		return "ok", nil
	}}); err != nil {
		t.Fatalf("注册工具失败: %v", err)
	}
	s := newLongRunTestService(t, srv.URL, reg)
	sess, err := s.CreateSession("审批身份", "manual", nil, "user", "封禁", ModeConfirm)
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	if err := s.StartRunner(sess); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	first := waitCard(t, s, sess.ID, "call_1")
	if strings.Contains(first.ToolArgs, "secret-one") {
		t.Fatalf("审批卡泄露了凭据: %s", first.ToolArgs)
	}
	if !strings.Contains(first.ToolArgs, "10.0.0.1") {
		t.Fatalf("审批卡应保留可见的目标信息: %s", first.ToolArgs)
	}
	if err := s.Confirm(sess.ID, first.CallID, first.MessageID, true); err != nil {
		t.Fatalf("批准 A 失败: %v", err)
	}
	second := waitCard(t, s, sess.ID, "call_2")
	if second.MessageID == first.MessageID {
		t.Fatal("两张卡不能共用消息身份")
	}
	// 旧标签页迟到的 A 决定：既不能批准 B，也不能改动 B。
	if err := s.Confirm(sess.ID, first.CallID, first.MessageID, true); err != ErrApprovalInactive {
		t.Fatalf("旧卡决定应被拒绝，实际 %v", err)
	}
	if err := s.Confirm(sess.ID, second.CallID, first.MessageID, true); err != ErrApprovalInactive {
		t.Fatalf("消息与调用不匹配应被拒绝，实际 %v", err)
	}
	if got := atomic.LoadInt32(&runs); got != 1 {
		t.Fatalf("B 尚在等待，不应执行，实际 %d", got)
	}
	// 双击 B：第一次成功后，第二次必须拿不到同一张卡。
	if err := s.Confirm(sess.ID, second.CallID, second.MessageID, true); err != nil {
		t.Fatalf("批准 B 失败: %v", err)
	}
	if err := s.Confirm(sess.ID, second.CallID, second.MessageID, true); err != ErrApprovalInactive {
		t.Fatalf("双击应只生效一次，实际 %v", err)
	}
	waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool { return x.Status == "idle" }, 5*time.Second)
	if card := s.ActiveApproval(sess.ID); card != nil {
		t.Fatalf("会话结束后不应残留审批卡: %+v", card)
	}
	if got := atomic.LoadInt32(&runs); got != 2 {
		t.Fatalf("两次批准应各执行一次，实际 %d", got)
	}
	if strings.Join(seenTokens, ",") != "secret-one,secret-two" {
		t.Fatalf("执行必须使用原始参数而不是脱敏展示: %v", seenTokens)
	}
}

func waitCard(t *testing.T, s *Service, sessionID uint, callID string) ApprovalCard {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if card := s.ActiveApproval(sessionID); card != nil && card.CallID == callID {
			return *card
		}
		if time.Now().After(deadline) {
			t.Fatalf("未等到审批卡 %s（当前 %+v）", callID, s.ActiveApproval(sessionID))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 会话在等待审批时被停止：工具不能执行，卡片撤下，批次其余调用记为未执行。
func TestStopDuringApprovalDispatchesNothing(t *testing.T) {
	var runs int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[`+
			`{"index":0,"id":"c1","type":"function","function":{"name":"host_ban_ip","arguments":"{}"}},`+
			`{"index":1,"id":"c2","type":"function","function":{"name":"host_ban_ip","arguments":"{}"}}`+
			`]}}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	reg := mcp.NewRegistry()
	if err := reg.Register(&mcp.Tool{Name: "host_ban_ip", Mutating: true, Handler: func(map[string]any) (string, error) {
		atomic.AddInt32(&runs, 1)
		return "ok", nil
	}}); err != nil {
		t.Fatal(err)
	}
	s := newLongRunTestService(t, srv.URL, reg)
	sess, err := s.CreateSession("停止审批", "manual", nil, "user", "封禁", ModeConfirm)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.StartRunner(sess); err != nil {
		t.Fatal(err)
	}
	waitCard(t, s, sess.ID, "c1")
	if err := s.Stop(sess.ID); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	waitSessionStatus(t, s, sess.ID, func(x *model.OpsAgentSession) bool { return x.Status == "interrupted" }, 5*time.Second)
	if got := atomic.LoadInt32(&runs); got != 0 {
		t.Fatalf("停止后不应执行任何工具，实际 %d", got)
	}
	// runner 在 Stop 置状态后还要走退出结算；等到两行都定稿再断言。
	var rows []model.OpsAgentMessage
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.db.Where("session_id = ? AND role = ?", sess.ID, "tool").Order("id asc").Find(&rows)
		settled := len(rows) == 2 && metaString(rows[0].Meta, "phase") == "" && metaString(rows[1].Meta, "phase") == ""
		if settled || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(rows) != 2 {
		t.Fatalf("工具行数 = %d, 期望 2: %+v", len(rows), rows)
	}
	if rows[0].Content != i18n.L("opsagent.approval_stopped", nil) {
		t.Fatalf("被停止的审批卡应明确未执行: %+v", rows[0])
	}
	if rows[1].Content != i18n.L("opsagent.history_not_dispatched", nil) {
		t.Fatalf("批次剩余调用应记为未分派: %+v", rows[1])
	}
	for _, r := range rows {
		if metaBool(r.Meta, "pending") {
			t.Fatalf("不应残留 pending: %s", r.Meta)
		}
	}
}

// 审批卡不能把命令本身也脱敏掉，否则用户无法判断批准的是什么；凭据仍必须隐藏。
func TestApprovalArgsShowsCommandButHidesSecrets(t *testing.T) {
	got := approvalArgs(`{"command":"systemctl restart nginx","token":"s3cret","path":"/etc/nginx/nginx.conf"}`)
	for _, want := range []string{"systemctl restart nginx", "/etc/nginx/nginx.conf"} {
		if !strings.Contains(got, want) {
			t.Fatalf("审批卡缺少可判断的信息 %q: %s", want, got)
		}
	}
	if strings.Contains(got, "s3cret") {
		t.Fatalf("审批卡泄露凭据: %s", got)
	}
}
