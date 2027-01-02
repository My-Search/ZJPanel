//go:build windows

package pkg

import (
	"context"
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

// Windows 上通过 pkg.Command / pkg.CommandContext 创建的子进程必须隐藏控制台窗口：
// 面板/Agent 以无控制台进程运行时，未隐藏的控制台子进程会在用户桌面闪出黑框
// （nginx Running 轮询走 sh 时曾因此每 15s 闪一次终端窗口）。
func TestCommandHidesConsoleWindow(t *testing.T) {
	for name, cmd := range map[string]*exec.Cmd{
		"Command":        Command("cmd.exe", "/c", "exit 0"),
		"CommandContext": CommandContext(context.Background(), "cmd.exe", "/c", "exit 0"),
	} {
		if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow {
			t.Fatalf("%s: HideWindow 未设置，子进程会弹控制台窗口", name)
		}
		if cmd.SysProcAttr.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP != 0 {
			t.Fatalf("%s: 不应默认带 CREATE_NEW_PROCESS_GROUP（由 SetProcessGroup 显式开启）", name)
		}
	}
}

// SetProcessGroup 与隐藏窗口共用 SysProcAttr：设置进程组时不能把 HideWindow 覆盖掉。
func TestSetProcessGroupKeepsHiddenWindow(t *testing.T) {
	cmd := Command("cmd.exe", "/c", "exit 0")
	SetProcessGroup(cmd)
	if !cmd.SysProcAttr.HideWindow {
		t.Fatalf("SetProcessGroup 后 HideWindow 丢失，子进程会弹控制台窗口")
	}
	if cmd.SysProcAttr.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatalf("SetProcessGroup 未设置 CREATE_NEW_PROCESS_GROUP")
	}

	// 未经 pkg.Command 创建的命令调用 SetProcessGroup 时也应补齐 HideWindow。
	raw := exec.Command("cmd.exe", "/c", "exit 0")
	SetProcessGroup(raw)
	if raw.SysProcAttr == nil || !raw.SysProcAttr.HideWindow {
		t.Fatalf("SetProcessGroup 对未隐藏的命令未生效")
	}
}
