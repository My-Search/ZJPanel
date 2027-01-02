//go:build windows

package pkg

import (
	"os/exec"
	"strconv"
	"syscall"
)

// prepareCommand 应用 Windows 子进程属性：隐藏控制台窗口（SW_HIDE / 不分配可见控制台）。
//
// 不设置 HideWindow 时，无控制台的父进程启动 cmd/sh/docker/netstat 这类控制台程序会新建一个
// 可见控制台窗口并在命令结束后消失，用户看到的就是「桌面反复闪黑框」。
func prepareCommand(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}

// SetProcessGroup 让命令在独立进程组中启动（Windows 用 CREATE_NEW_PROCESS_GROUP），
// 并同步隐藏控制台窗口（见 prepareCommand）。两者都写 SysProcAttr，统一在一处设置避免漏项。
func SetProcessGroup(cmd *exec.Cmd) {
	prepareCommand(cmd)
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

// KillProcessTree 强制结束命令及其子进程：Windows 下用 taskkill /T /F 递归结束进程树。
func KillProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	kill := Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	_ = kill.Run()
	return nil
}

// KillProcessTreeHard 同 KillProcessTree（Windows 无 TERM/KILL 分级）。
func KillProcessTreeHard(cmd *exec.Cmd) { _ = KillProcessTree(cmd) }
