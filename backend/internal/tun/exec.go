package tun

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"zjpanel/backend/internal/pkg"
)

// execCommand 执行外部命令并合并 stdout/stderr。
// 各平台配置网卡都依赖系统自带工具（ip / netsh / ifconfig），
// 统一在这里收口。
var execCommand = func(name string, args ...string) (string, error) {
	out, err := pkg.Command(name, args...).CombinedOutput()
	return string(out), err
}

// run 执行命令，失败时把输出拼进错误（各平台的网卡命令错误信息都在 stderr）。
func run(args ...string) error {
	out, err := execCommand(args[0], args[1:]...)
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s 失败: %s", strings.Join(args, " "), msg)
	}
	return nil
}

// Platform 返回当前平台能否建 TUN，供面板在 UI 上提前提示。
func Platform() (ok bool, reason string) {
	switch runtime.GOOS {
	case "linux", "windows", "darwin":
		return true, ""
	default:
		return false, "当前平台（" + runtime.GOOS + "）不支持 TUN 隧道"
	}
}

// hasCommand 判断系统里是否有某个命令，用于给出「缺少 iproute2」这类明确错误。
func hasCommand(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// missingCmdErr 组装缺命令的错误信息。
func missingCmdErr(name, hint string) error {
	msg := "缺少命令 " + name
	if strings.TrimSpace(hint) != "" {
		msg += "：" + hint
	}
	return fmt.Errorf("%s", msg)
}
