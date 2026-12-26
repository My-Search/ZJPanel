//go:build windows

package shellexec

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

var shellNames = []string{"cmd", "powershell", "bash"}

// newCommand Windows：默认 cmd /c。
//
// /d 跳过 AutoRun 注册表钩子（否则用户机器上的 AutoRun 脚本会污染输出），
// /s 让 cmd 按「外层引号剥掉、其余原样执行」的规则解析，与脚本调用方预期一致。
// powershell 走 -NonInteractive -NoProfile：不加 -NoProfile 时用户的 profile 可能
// 输出欢迎语/别名，混进 stdout 会让工具结果不可读。
func newCommand(command, shell string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "", "cmd":
		cmd = exec.Command("cmd.exe", "/d", "/s", "/c", command)
	case "powershell", "pwsh":
		bin := "powershell.exe"
		if _, err := exec.LookPath(bin); err != nil {
			bin = "pwsh.exe"
		}
		cmd = exec.Command(bin, "-NoProfile", "-NonInteractive", "-Command", command)
	case "bash":
		// Git Bash / WSL 的 bash 在部分机器上存在；不存在时明确报错，不假装成功。
		path, err := exec.LookPath("bash.exe")
		if err != nil {
			if path, err = exec.LookPath("bash"); err != nil {
				return nil, fmt.Errorf("当前平台未找到 bash（请安装 Git Bash 或改用 powershell/cmd 外壳）")
			}
		}
		cmd = exec.Command(path, "-lc", command)
	default:
		return nil, fmt.Errorf("当前平台只支持 %s 外壳（收到 %q）", strings.Join(shellNames, "/"), shell)
	}
	cmd.Env = withEnvDefaults(os.Environ(), platformEnvDefaults())
	// 服务身份下跑命令不能弹控制台窗口（交互会话/服务里都会闪窗或被抢占前台）。
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd, nil
}

// platformEnvDefaults 补上 Windows 服务环境可能缺失的用户目录与用户名；
// Git Bash 及依赖 HOME 的 CLI 也会读取 HOME/USER，统一指向同一用户目录。
func platformEnvDefaults() []envDefault {
	home := strings.TrimSpace(os.Getenv("USERPROFILE"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		home = strings.TrimSpace(os.Getenv("HOMEDRIVE") + os.Getenv("HOMEPATH"))
	}
	username := strings.TrimSpace(os.Getenv("USERNAME"))
	if username == "" {
		if u, err := user.Current(); err == nil {
			username = u.Username
		}
	}
	return []envDefault{
		{key: "HOME", value: home},
		{key: "USERPROFILE", value: home},
		{key: "USER", value: username},
		{key: "USERNAME", value: username},
	}
}

// Kill 终止进程树：cmd.exe 只是外壳，真正干活的是它的子进程，
// 必须 taskkill /T 才能带走整棵树；之后仍兜底杀首进程（taskkill 不可用时）。
func Kill(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	kill := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = kill.Run()
	_ = cmd.Process.Kill()
}
