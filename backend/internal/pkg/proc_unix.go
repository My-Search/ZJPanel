//go:build !windows

package pkg

import (
	"os/exec"
	"syscall"
)

// prepareCommand Unix 无「可见控制台窗口」概念，无需额外属性；
// 需要按进程组回收子进程的调用方显式调用 SetProcessGroup。
func prepareCommand(*exec.Cmd) {}

// SetProcessGroup 让命令在独立进程组中启动：停止时可按组回收全部子进程
// （bash -c 派生的 npm/docker 等子进程不会因为只杀 shell 而残留）。
func SetProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// KillProcessTree 强制结束命令及其子进程：先整组 SIGTERM，宽限后 SIGKILL。
// 返回 nil 表示已发出信号（进程可能已自行退出）。
func KillProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	// 负 pid = 整个进程组；组不存在时回退单进程。
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	return nil
}

// KillProcessTreeHard 直接 SIGKILL 整组（宽限期结束后的兜底）。
func KillProcessTreeHard(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
