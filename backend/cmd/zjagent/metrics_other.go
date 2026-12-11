//go:build !linux

package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"

	"zjpanel/backend/internal/agentproto"
)

// Windows/macOS 指标：gopsutil 跨平台采集。Linux 仍走 /proc（metrics_linux.go），
// 保持旧版语义与低开销。

func collect() agentproto.Metrics {
	m := agentproto.Metrics{T: time.Now()}
	if v, err := load.Avg(); err == nil {
		m.Load1, m.Load5, m.Load15 = v.Load1, v.Load5, v.Load15
	}
	if v, err := mem.VirtualMemory(); err == nil {
		m.MemTotal, m.MemAvailable = v.Total, v.Available
	}
	if p, err := cpu.Percent(0, false); err == nil && len(p) > 0 {
		m.CPU = p[0]
	}
	if u, err := host.Uptime(); err == nil {
		m.Uptime = u
	}
	conns := panelConnections()
	m.Conns = len(conns)
	m.SSHSessions = countSSHConns(conns)
	m.Ports = portsFromConns(conns)
	m.NetIn, m.NetOut = collectNet()
	if root := systemRoot(); root != "" {
		if u, err := disk.Usage(root); err == nil {
			m.DiskTotal, m.DiskUsed = u.Total, u.Used
		}
	}
	return m
}

func collectPorts() []agentproto.Port {
	return portsFromConns(panelConnections())
}

// collectNet 汇总全部非环回网卡的累计收发字节（与面板「走势监控」口径一致）。
func collectNet() (in, out uint64) {
	stats, err := gnet.IOCounters(true)
	if err != nil {
		return 0, 0
	}
	for _, s := range stats {
		// Windows 叫 "Loopback"，macOS 叫 "lo0"；前缀判断兼容全部。
		if strings.HasPrefix(strings.ToLower(s.Name), "lo") {
			continue
		}
		in += s.BytesRecv
		out += s.BytesSent
	}
	return in, out
}

func systemRoot() string {
	if runtime.GOOS == "windows" {
		if d := strings.TrimSpace(os.Getenv("SystemDrive")); d != "" {
			if !strings.HasSuffix(d, `\`) {
				d += `\`
			}
			return d
		}
		return `C:\`
	}
	return "/"
}

// panelConnections 合并 IPv4/IPv6 TCP 连接表；gopsutil 在 Windows 用扩展 TCP 表，
// macOS 通过 lsof 读取（Agent 以 root/root 权限运行）。
func panelConnections() []gnet.ConnectionStat {
	var out []gnet.ConnectionStat
	for _, proto := range []string{"tcp", "tcp6"} {
		cs, err := gnet.Connections(proto)
		if err != nil {
			continue
		}
		out = append(out, cs...)
	}
	return out
}

func portsFromConns(conns []gnet.ConnectionStat) []agentproto.Port {
	ports := make([]agentproto.Port, 0, len(conns))
	for _, c := range conns {
		if !strings.EqualFold(c.Status, "LISTEN") {
			continue
		}
		ip := c.Laddr.IP
		port := int(c.Laddr.Port)
		if port <= 0 {
			continue
		}
		if ip == "" || ip == "::" || ip == "0.0.0.0" {
			ip = "0.0.0.0"
		}
		proto := "tcp"
		if strings.Contains(ip, ":") {
			proto = "tcp6"
		}
		p := agentproto.Port{Proto: proto, Addr: ip, Port: port}
		if c.Pid > 0 {
			p.Process = processName(uint32(c.Pid))
		}
		ports = append(ports, p)
	}
	// 同端口双栈只留一条；非回环优先。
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

func countSSHConns(conns []gnet.ConnectionStat) int {
	n := 0
	for _, c := range conns {
		if strings.EqualFold(c.Status, "ESTABLISHED") && c.Laddr.Port == 22 {
			n++
		}
	}
	return n
}

var (
	procNameMu sync.Mutex
	procNames  = map[uint32]string{}
)

func processName(pid uint32) string {
	procNameMu.Lock()
	if n, ok := procNames[pid]; ok {
		procNameMu.Unlock()
		return n
	}
	procNameMu.Unlock()
	name := fmt.Sprintf("pid:%d", pid)
	if p, err := process.NewProcess(int32(pid)); err == nil {
		if n, err := p.Name(); err == nil && n != "" {
			name = n
		}
	}
	procNameMu.Lock()
	if len(procNames) > 512 { // 简单上限，避免长期运行无限增长
		procNames = map[uint32]string{}
	}
	procNames[pid] = name
	procNameMu.Unlock()
	return name
}
