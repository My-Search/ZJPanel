package portforward

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

var ssUserRe = regexp.MustCompile(`users:\(\("([^"]+)",pid=(\d+)`)

// ConflictOwner 是 bind EADDRINUSE 时从 ss 解析出的占用进程信息。
type ConflictOwner struct {
	ProcessName string
	PID         int
	Message     string
}

// DiagnoseConflictOwner 在 bind 返回 EADDRINUSE 后，用 ss 提取占用进程名/PID。
// 只作为报错增强：ss 不存在或解析失败时返回空 Message，不影响主流程。
func DiagnoseConflictOwner(port int, network string) ConflictOwner {
	if port <= 0 {
		return ConflictOwner{}
	}
	cmd := exec.Command("ss", "-H", "-tulpn")
	out, err := cmd.Output()
	if err != nil {
		return ConflictOwner{}
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		local := fields[3]
		idx := strings.LastIndex(local, ":")
		if idx < 0 {
			continue
		}
		if p, err := strconv.Atoi(local[idx+1:]); err != nil || p != port {
			continue
		}
		if network == "udp" && !strings.Contains(line, "UDP") {
			continue
		}
		if network == "tcp" && strings.Contains(line, "UDP") {
			continue
		}
		res := ConflictOwner{}
		if m := ssUserRe.FindStringSubmatch(line); len(m) == 3 {
			res.ProcessName = m[1]
			res.PID, _ = strconv.Atoi(m[2])
		}
		if res.PID > 0 {
			res.Message = fmt.Sprintf("端口 %d 已被 %s (pid %d) 占用", port, res.ProcessName, res.PID)
		} else {
			res.ProcessName = "未知进程"
			res.Message = fmt.Sprintf("端口 %d 已被占用", port)
		}
		return res
	}
	return ConflictOwner{}
}

// DiagnoseConflict 兼容只需要可读报错的调用方。
func DiagnoseConflict(port int, network string) string {
	return DiagnoseConflictOwner(port, network).Message
}

// IsAddrInUse 判断 bind 错误是否为端口占用。
func IsAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "address already in use")
}
