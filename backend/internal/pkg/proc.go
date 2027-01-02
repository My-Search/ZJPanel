package pkg

import (
	"context"
	"os/exec"
	"time"
)

// Command 创建子进程命令，并套用平台级子进程属性。
//
// 后端拉起外部控制台程序（cmd / sh / docker / netstat / taskkill …）一律走这里，不要直接
// exec.Command：Windows 上面板与 Agent 常以无控制台的进程身份运行（Explorer 启动的 GUI 进程、
// Windows 服务），此时启动控制台程序默认会新建可见控制台窗口，在用户桌面闪出黑框（默认终端为
// Windows Terminal 时表现为闪一下终端窗口）。平台差异见 prepareCommand。
func Command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	prepareCommand(cmd)
	return cmd
}

// CommandContext 同 Command，额外绑定 ctx 取消。
// 超时/取消后回收整棵进程树由 WaitProcess 负责（先 KillProcessTree 再兜底强杀）。
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	prepareCommand(cmd)
	return cmd
}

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
