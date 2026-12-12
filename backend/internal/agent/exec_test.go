package agent

import (
	"strings"
	"testing"
)

// 未上线的 Agent 必须在面板侧就被拒绝：此时下发 exec_start 只会石沉大海。
func TestStartExecOfflineRejected(t *testing.T) {
	s := &Service{}
	err := s.StartExec(7, "exec-1", "echo hi", "", "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "离线") {
		t.Fatalf("离线 Agent 应报离线错误，得到 %v", err)
	}
}

func TestStartExecRejectsEmptyInput(t *testing.T) {
	s := &Service{}
	if err := s.StartExec(7, "", "echo hi", "", "", nil, nil); err == nil {
		t.Fatal("缺少执行会话 ID 必须报错")
	}
	if err := s.StartExec(7, "exec-1", "", "", "", nil, nil); err == nil {
		t.Fatal("空命令必须报错")
	}
}

// 执行会话不存在时取消要返回错误（调用方据此判断进程是否还在跑）。
func TestCancelExecUnknownStream(t *testing.T) {
	s := &Service{}
	if err := s.CancelExec(7, "exec-404"); err == nil {
		t.Fatal("取消不存在的执行会话应返回错误")
	}
}

// 连接断开时在跑的命令必须收到退出回调（否则任务永远停在 running）。
func TestCloseExecsForConnNotifiesExit(t *testing.T) {
	s := &Service{execs: map[string]*ExecStream{}}
	c := &conn{}
	var gotCode int
	var gotErr string
	called := 0
	st := &ExecStream{HostID: 3, ID: "exec-1", conn: c, onExit: func(code int, errMsg string) {
		called++
		gotCode, gotErr = code, errMsg
	}}
	s.execs[execKey(3, "exec-1")] = st
	other := &ExecStream{HostID: 4, ID: "exec-2", conn: &conn{}}
	s.execs[execKey(4, "exec-2")] = other

	s.closeExecsForConn(c, "Agent 连接断开")

	if called != 1 || gotCode != -1 || !strings.Contains(gotErr, "断开") {
		t.Fatalf("应只通知本连接上的执行流，且带断开原因；得到 called=%d code=%d err=%q", called, gotCode, gotErr)
	}
	if _, ok := s.execs[execKey(4, "exec-2")]; !ok {
		t.Fatal("其他连接上的执行流不应被清理")
	}
}
