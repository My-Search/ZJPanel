//go:build !windows

package shellexec

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"

	"zjpanel/backend/internal/pkg"
)

var shellNames = []string{"sh", "bash"}

// newCommand Unix/macOS：默认 sh -lc。
//
// 用 -l（登录 shell）是为了让 PATH 等环境与用户 SSH 登录时一致：运维脚本里的
// docker/nginx/systemctl 往往只写在 /etc/profile、/etc/profile.d 里。代价是
// profile 里若有 cd，会覆盖 New 设置的 cwd，因此需要精确 cwd 的场景应显式传
// shell="sh" 之外的处理交给调用方描述。
func newCommand(command, shell string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	var shellPath string
	switch strings.TrimSpace(shell) {
	case "", "sh":
		path := "/bin/sh"
		if _, err := os.Stat(path); err != nil {
			path = "sh"
		}
		shellPath = path
		cmd = pkg.Command(path, "-lc", command)
	case "bash":
		path, err := exec.LookPath("bash")
		if err != nil {
			path = "/bin/bash"
		}
		shellPath = path
		cmd = pkg.Command(path, "-lc", command)
	default:
		return nil, fmt.Errorf("当前平台只支持 %s 外壳（收到 %q）", strings.Join(shellNames, "/"), shell)
	}
	cmd.Env = withEnvDefaults(os.Environ(), platformEnvDefaults(shellPath))
	// Setsid：子进程成为新会话/进程组组长，Kill 时能 -pid 一次带走整棵树。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, nil
}

// platformEnvDefaults 为脱离登录会话的服务进程补齐 shell 常用环境。
// 优先从系统用户库读取真实 home/用户名，避免把 root 误当普通用户。
func platformEnvDefaults(shellPath string) []envDefault {
	home, username := "", ""
	if u, err := user.Current(); err == nil {
		home, username = u.HomeDir, u.Username
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if os.Geteuid() == 0 {
		if home == "" {
			home = "/root"
		}
		if username == "" {
			username = "root"
		}
	}
	if username == "" {
		username = strings.TrimSpace(os.Getenv("LOGNAME"))
	}
	return []envDefault{
		{key: "HOME", value: home},
		{key: "USER", value: username},
		{key: "LOGNAME", value: username},
		{key: "SHELL", value: shellPath},
	}
}

// Kill 终止进程树：先按进程组整组 SIGKILL，再兜底杀首进程。
func Kill(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}
