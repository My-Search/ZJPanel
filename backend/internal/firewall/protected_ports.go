// 不可变管理端口自动派生：SSH 与（本机模式下的）面板端口永远在白名单内，
// 避免用户误删规则把管理面关在门外。对应设计文档 4.2。
package firewall

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DetectSSHPorts 从 sshd 配置与实际监听套接字中提取 SSH 端口，默认始终保留 22。
func DetectSSHPorts() []int {
	seen := map[int]bool{}
	for _, f := range sshConfigFiles() {
		parseSSHConfig(f, seen, 0)
	}
	// 读取 /proc 中 sshd 实际监听端口，防止「改了配置但没 reload」导致端口不一致。
	for _, p := range sshdListenPorts() {
		seen[p] = true
	}
	seen[22] = true
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func sshConfigFiles() []string {
	root := "/etc/ssh/sshd_config"
	var files []string
	if _, err := os.Stat(root); err == nil {
		files = append(files, root)
	}
	// 兼容 sshd_config.d 目录约定（即使主配置没有 Include，也补扫一次）。
	if extra, err := filepath.Glob("/etc/ssh/sshd_config.d/*.conf"); err == nil {
		files = append(files, extra...)
	}
	return files
}

// parseSSHConfig 解析 Port 与 Include 指令；depth 防止 Include 循环。
func parseSSHConfig(path string, seen map[int]bool, depth int) {
	if depth > 4 {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) < 2 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "port":
			if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 && n <= 65535 {
				seen[n] = true
			}
		case "include":
			for _, pattern := range fields[1:] {
				if !filepath.IsAbs(pattern) {
					pattern = filepath.Join("/etc/ssh", pattern)
				}
				matches, err := filepath.Glob(pattern)
				if err != nil {
					continue
				}
				for _, m := range matches {
					parseSSHConfig(m, seen, depth+1)
				}
			}
		}
	}
}

// sshdListenPorts 通过 /proc/<pid>/fd 与 /proc/net/tcp 匹配 sshd 的监听端口。
func sshdListenPorts() []int {
	sshInodes := map[string]bool{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() || !isDigits(e.Name()) {
			continue
		}
		dir := "/proc/" + e.Name()
		comm, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "sshd" {
			continue
		}
		fdDir := filepath.Join(dir, "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if strings.HasPrefix(link, "socket:[") && strings.HasSuffix(link, "]") {
				sshInodes[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
			}
		}
	}
	if len(sshInodes) == 0 {
		return nil
	}

	var ports []int
	for _, proc := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(proc)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		first := true
		for sc.Scan() {
			if first {
				first = false
				continue
			}
			fields := strings.Fields(sc.Text())
			if len(fields) < 10 || fields[3] != "0A" { // 0A = LISTEN
				continue
			}
			if !sshInodes[fields[9]] {
				continue
			}
			addr := fields[1]
			idx := strings.LastIndex(addr, ":")
			if idx < 0 {
				continue
			}
			port, err := strconv.ParseUint(addr[idx+1:], 16, 16)
			if err == nil && port > 0 {
				ports = append(ports, int(port))
			}
		}
		_ = f.Close()
	}
	return ports
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
