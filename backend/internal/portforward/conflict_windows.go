//go:build windows

package portforward

import (
	"strconv"
	"strings"

	"zjpanel/backend/internal/pkg"
)

// diagnoseConflictOS Windows 没有 ss：用 netstat -ano 找占用该端口的 LISTENING 记录，
// 再用 tasklist 把 PID 映射成进程名（两者都是系统自带，无需额外依赖）。
func diagnoseConflictOS(port int, network string) (ConflictOwner, bool) {
	out, err := pkg.Command("netstat", "-ano").Output()
	if err != nil {
		return ConflictOwner{}, false
	}
	wantUDP := network == "udp"
	suffix := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 {
			continue
		}
		proto := strings.ToUpper(fields[0])
		isUDP := strings.HasPrefix(proto, "UDP")
		if isUDP != wantUDP {
			continue
		}
		if !strings.HasSuffix(fields[1], suffix) {
			continue
		}
		// TCP: Proto Local Foreign State PID；UDP: Proto Local *:* PID
		if !wantUDP && !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		pidField := fields[len(fields)-1]
		pid, _ := strconv.Atoi(pidField)
		if pid <= 0 {
			continue
		}
		return ownerMessage(port, windowsProcessName(pid), pid), true
	}
	return ConflictOwner{}, true
}

// windowsProcessName 用 tasklist 取 PID 对应的镜像名（失败返回空串）。
func windowsProcessName(pid int) string {
	out, err := pkg.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	line = strings.Trim(line, "\"")
	if line == "" || strings.HasPrefix(line, "INFO:") {
		return ""
	}
	if name, _, ok := strings.Cut(line, "\","); ok {
		return strings.Trim(name, "\"")
	}
	return ""
}
