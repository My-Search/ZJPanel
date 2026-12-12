//go:build windows

package shellexec

import "testing"

// printCwdCommand 打印当前目录（用于 cwd 断言）。
func printCwdCommand() string { return "cd" }

func TestNewDefaultUsesCmd(t *testing.T) {
	cmd, err := New("echo hi", "", "")
	if err != nil {
		t.Fatalf("构造命令失败: %v", err)
	}
	want := []string{"cmd.exe", "/d", "/s", "/c", "echo hi"}
	if len(cmd.Args) != len(want) {
		t.Fatalf("参数不符: %v", cmd.Args)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Fatalf("参数不符: %v", cmd.Args)
		}
	}
}

func TestNewPowershell(t *testing.T) {
	cmd, err := New("Get-Location", "powershell", "")
	if err != nil {
		t.Fatalf("构造 powershell 命令失败: %v", err)
	}
	// 不要 -NoProfile：用户 profile 的输出会混进工具结果。
	found := false
	for _, a := range cmd.Args {
		if a == "-NoProfile" {
			found = true
		}
	}
	if !found {
		t.Fatalf("powershell 应带 -NoProfile，否则 profile 输出会污染工具结果: %v", cmd.Args)
	}
	if cmd.Args[len(cmd.Args)-1] != "Get-Location" {
		t.Fatalf("参数不符: %v", cmd.Args)
	}
}

func TestNewRejectsUnixShell(t *testing.T) {
	if _, err := New("echo hi", "zsh", ""); err == nil {
		t.Fatal("Windows 上不支持的 Unix 外壳应报错")
	}
}
