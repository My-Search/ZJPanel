package pkg

import (
	"context"
	"os/exec"
	"time"
)

// WaitProcess 等待命令结束，并在超时 / ctx 取消时结束整棵进程树（含 bash -c 派生的子进程）。
// timeout<=0 表示不设超时；ctx 为 nil 视为不可取消。
// 返回 cmd.Wait 的错误、是否超时、是否被调用方停止。
func WaitProcess(ctx context.Context, cmd *exec.Cmd, timeout time.Duration) (err error, timedOut, canceled bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var timeoutC <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timeoutC = t.C
	}
	select {
	case err = <-done:
		return err, false, false
	case <-timeoutC:
		err = terminateTree(cmd, done)
		return err, true, false
	case <-ctx.Done():
		err = terminateTree(cmd, done)
		return err, false, true
	}
}

// terminateTree 先整组 SIGTERM，宽限 5s 未退出再 SIGKILL，返回 Wait 的错误（超时则可能为 nil）。
func terminateTree(cmd *exec.Cmd, done <-chan error) error {
	_ = KillProcessTree(cmd)
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
	}
	KillProcessTreeHard(cmd)
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		return nil
	}
}
