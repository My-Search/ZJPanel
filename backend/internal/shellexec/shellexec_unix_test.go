//go:build !windows

package shellexec

import (
	"strings"
	"testing"
)

// printCwdCommand 打印当前目录（用于 cwd 断言）。
func printCwdCommand() string { return "pwd" }

func TestNewDefaultUsesShLogin(t *testing.T) {
	cmd, err := New("echo hi", "", "")
	if err != nil {
		t.Fatalf("构造命令失败: %v", err)
	}
	// -l 让 PATH 与用户登录时一致（运维脚本依赖 /etc/profile.d）。
	if len(cmd.Args) != 3 || cmd.Args[1] != "-lc" || cmd.Args[2] != "echo hi" {
		t.Fatalf("参数不符: %v", cmd.Args)
	}
	// Setsid 是「取消时整棵树被杀」的前提。
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid {
		t.Fatal("命令必须以独立会话启动，否则取消时杀不掉子进程")
	}
}

func TestNewBash(t *testing.T) {
	cmd, err := New("echo hi", "bash", "")
	if err != nil {
		t.Fatalf("构造 bash 命令失败: %v", err)
	}
	if cmd.Args[1] != "-lc" {
		t.Fatalf("参数不符: %v", cmd.Args)
	}
}

func TestNewRejectsWindowsShell(t *testing.T) {
	if _, err := New("echo hi", "powershell", ""); err == nil {
		t.Fatal("Unix 上请求 powershell 应报错，而不是静默用 sh")
	}
}

// systemd 服务环境没有 HOME/USER 时，sh -lc 里的 go 会报 module cache not found。
func TestNewInjectsMissingHomeUser(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USER", "")
	t.Setenv("LOGNAME", "")
	cmd, err := New("go version", "", "")
	if err != nil {
		t.Fatalf("构造命令失败: %v", err)
	}
	env := map[string]string{}
	for _, kv := range cmd.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	for _, key := range []string{"HOME", "USER", "LOGNAME", "SHELL"} {
		if strings.TrimSpace(env[key]) == "" {
			t.Fatalf("%s 应被注入非空默认值: %v", key, cmd.Env)
		}
	}
}
