//go:build windows

package pkg

import (
	"os/exec"
	"strconv"
	"syscall"
)

// SetProcessGroup 让命令在独立进程组中启动（Windows 用 CREATE_NEW_PROCESS_GROUP）。
func SetProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

// KillProcessTree 强制结束命令及其子进程：Windows 下用 taskkill /T /F 递归结束进程树。
func KillProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	_ = kill.Run()
	return nil
}

// KillProcessTreeHard 同 KillProcessTree（Windows 无 TERM/KILL 分级）。
func KillProcessTreeHard(cmd *exec.Cmd) { _ = KillProcessTree(cmd) }
