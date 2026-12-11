//go:build linux

package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/agentproto"
)

// Linux 保留直接解析 /proc 的轻量实现（无 gopsutil 依赖，指标语义与旧版一致）。

func collect() agentproto.Metrics {
	m := agentproto.Metrics{T: time.Now(), Ports: collectPorts()}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fs := strings.Fields(string(b))
		if len(fs) >= 3 {
			m.Load1, _ = strconv.ParseFloat(fs[0], 64)
			m.Load5, _ = strconv.ParseFloat(fs[1], 64)
			m.Load15, _ = strconv.ParseFloat(fs[2], 64)
		}
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(b)))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) < 2 {
				continue
			}
			v, _ := strconv.ParseUint(f[1], 10, 64)
			switch f[0] {
			case "MemTotal:":
				m.MemTotal = v * 1024
			case "MemAvailable:":
				m.MemAvailable = v * 1024
			}
		}
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		f := strings.Fields(string(b))
		if len(f) > 0 {
			u, _ := strconv.ParseFloat(f[0], 64)
			m.Uptime = uint64(u)
		}
	}
	m.Conns = countConns()
	m.SSHSessions = countSSH()
	m.DiskTotal, m.DiskUsed = diskUsage("/")
	m.CPU = cpuPercent()
	m.NetIn, m.NetOut = collectNet()
	return m
}

// collectNet 汇总 /proc/net/dev 里全部非环回网卡的累计收发字节。
// 与「走势监控」的接口速率口径一致：只看物理/虚拟网卡，不计 lo。
func collectNet() (in, out uint64) {
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		if name == "" || name == "lo" {
			continue
		}
		f := strings.Fields(line[i+1:])
		if len(f) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(f[0], 10, 64)
		tx, _ := strconv.ParseUint(f[8], 10, 64)
		in += rx
		out += tx
	}
	return in, out
}

func collectPorts() []agentproto.Port {
	ports := []agentproto.Port{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		proto := "tcp"
		if strings.HasSuffix(f, "tcp6") {
			proto = "tcp6"
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		for _, line := range lines[1:] {
			fld := strings.Fields(line)
			if len(fld) < 4 || fld[3] != "0A" { // 0A = LISTEN
				continue
			}
			parts := strings.Split(fld[1], ":")
			if len(parts) != 2 {
				continue
			}
			port, _ := strconv.ParseInt(parts[1], 16, 32)
			addr := hexAddr(parts[0])
			if addr == "00000000000000000000000000000000" || addr == "00000000" {
				addr = "0.0.0.0"
			}
			ports = append(ports, agentproto.Port{Proto: proto, Addr: addr, Port: int(port)})
		}
	}
	// 同端口 IPv4/IPv6 双栈只保留一条，避免表格刷屏。
	// 若先出现的是回环地址、后出现的是非回环监听，优先保留后者（暴露面审计需要真实对外地址）。
	idx := map[int]int{}
	out := ports[:0]
	for _, p := range ports {
		if i, ok := idx[p.Port]; ok {
			if isLoopbackAddr(out[i].Addr) && !isLoopbackAddr(p.Addr) {
				out[i] = p
			}
			continue
		}
		idx[p.Port] = len(out)
		out = append(out, p)
	}
	return out
}

func hexAddr(h string) string {
	if strings.Contains(h, ":") || len(h) == 32 {
		// IPv6 只展示后 8 位，避免表格过长
		if len(h) >= 8 {
			return "v6:" + strings.ToLower(h[len(h)-8:])
		}
	}
	n, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return h
	}
	return fmt.Sprintf("%d.%d.%d.%d", byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
}

func countConns() int {
	n := 0
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if b, err := os.ReadFile(f); err == nil {
			n += len(strings.Split(string(b), "\n")) - 2
		}
	}
	return n
}

func countSSH() int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		cmdline := "/proc/" + e.Name() + "/cmdline"
		b, err := os.ReadFile(cmdline)
		if err != nil {
			continue
		}
		s := strings.ReplaceAll(string(b), "\x00", " ")
		if strings.HasPrefix(s, "sshd: ") || strings.Contains(s, "/sshd ") {
			if strings.Contains(s, "@") {
				n++
			}
		}
	}
	return n
}

func diskUsage(path string) (total, used uint64) { return diskUsageOS(path) }

// cpuPercent 用 /proc/stat 两次采样差值近似瞬时占用（首次返回 0）。
var (
	cpuMu   sync.Mutex
	cpuPrev struct{ idle, total uint64 }
)

func cpuPercent() float64 {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	line := strings.Split(string(b), "\n")[0]
	f := strings.Fields(line)
	if len(f) < 8 {
		return 0
	}
	var idle, total uint64
	for i, v := range f[1:] {
		n, _ := strconv.ParseUint(v, 10, 64)
		total += n
		if i == 3 || i == 4 { // idle + iowait
			idle += n
		}
	}
	cpuMu.Lock()
	defer cpuMu.Unlock()
	prev := cpuPrev
	cpuPrev = struct{ idle, total uint64 }{idle, total}
	if prev.total == 0 || total <= prev.total {
		return 0
	}
	dt := total - prev.total
	di := idle - prev.idle
	return float64(dt-di) * 100 / float64(dt)
}
