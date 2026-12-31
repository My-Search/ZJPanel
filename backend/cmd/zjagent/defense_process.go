package main

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gnet "github.com/shirou/gopsutil/v4/net"
	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/procstat"
)

type processMark struct {
	start    int64
	user     string
	hot      int
	reported string
	elevated bool
}
type processBaseline struct {
	processes map[int32]processMark
	listeners map[string]bool
}

// 只上传信号组合与进程身份，不保存命令行、环境变量和业务请求。
func (b *processBaseline) observe(rows []procstat.Info, connections []gnet.ConnectionStat, readExe func(int32) string, emit eventSink) {
	parents := map[int32]string{}
	for _, p := range rows {
		parents[p.PID] = p.Name
	}
	listeners := map[string]bool{}
	bound := map[uint32]bool{}
	for _, l := range activeListeners(connections) {
		bound[uint32(l.Port)] = true
		key := fmt.Sprintf("%s:%d/%s", l.Addr, l.Port, l.Proto)
		if !listeners[key] && b.listeners != nil && !b.listeners[key] && !isLoopbackAddr(l.Addr) {
			emit(map[string]any{"kind": "new_listener", "process": l.Process, "severity": "warn", "evidence": map[string]any{"listener": key}})
		}
		listeners[key] = true
	}
	if connections != nil {
		b.listeners = listeners
	}
	external := map[int32]string{}
	for _, c := range connections {
		if c.Status != "ESTABLISHED" || bound[c.Laddr.Port] {
			continue
		}
		ip, err := netip.ParseAddr(c.Raddr.IP)
		if err == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
			external[c.Pid] = ip.String()
		}
	}
	next := map[int32]processMark{}
	for _, p := range rows {
		old := b.processes[p.PID]
		if old.start != p.StartedAt || p.StartedAt == 0 {
			old = processMark{}
		}
		m := processMark{start: p.StartedAt, user: p.User, reported: old.reported, elevated: p.User == "root" && (old.elevated || old.user != "" && old.user != "root")}
		if p.CPU >= 80 {
			m.hot = old.hot + 1
		}
		next[p.PID] = m
		exe := readExe(p.PID)
		parent := parents[p.PPID]
		web := strings.HasPrefix(parent, "php-fpm") || slices.Contains([]string{"nginx", "httpd", "apache2"}, parent)
		tmp := underAny(exe, []string{"/tmp", "/dev/shm", "/var/tmp"})
		deleted := strings.HasSuffix(exe, " (deleted)")
		shell := slices.Contains([]string{"sh", "bash", "dash", "zsh"}, filepath.Base(exe))
		peer := external[p.PID]
		kind := "process_anomaly"
		severity := "warn"
		var signals []string
		if m.elevated {
			kind = "process_privilege"
			signals = append(signals, "privilege")
		}
		if web && (tmp || shell) {
			signals = append(signals, "webChild")
		}
		if peer != "" && (tmp || deleted) {
			signals = append(signals, "unusualPeer")
		}
		if m.hot >= 3 && peer != "" && (tmp || deleted || web) {
			signals = append(signals, "sustainedCompute")
		}
		if len(signals) == 0 {
			continue
		}
		if len(signals) > 1 {
			severity = "critical"
		}
		// 首次外联只能产生预警；后续连续高负载等新增证据仍可升级一次。
		if old.reported == severity || old.reported == "critical" {
			continue
		}
		m.reported = severity
		next[p.PID] = m
		emit(map[string]any{"kind": kind, "severity": severity, "process": p.Name, "user": p.User, "path": exe, "evidence": map[string]any{"pid": p.PID, "ppid": p.PPID, "parent": parent, "peer": peer, "cpu": int(p.CPU), "signals": signals}})
	}
	b.processes = next
}
func (c *client) monitorProcesses(ctx context.Context) {
	var base processBaseline
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		p := currentPolicy()
		if p.Enabled && p.Processes {
			run, cancel := context.WithTimeout(ctx, 12*time.Second)
			list, err := processCollector.Collect(run, procstat.Query{Sort: "cpu", Desc: true, Limit: 1000})
			conns, netErr := gnet.ConnectionsWithContext(run, "inet")
			cancel()
			state := agentproto.MonitorStatus{State: "ready", Time: time.Now().Unix()}
			if netErr != nil {
				state.Failed++
				conns = nil
			}
			if err != nil || list == nil || len(list.Processes) == 0 {
				state.Failed++
			} else if currentPolicy().Hash() == p.Hash() {
				state.Checked = len(list.Processes)
				if list.PIDNamespaceIsolated || state.Checked < list.Total {
					state.Failed++
				}
				base.observe(list.Processes, conns, func(pid int32) string { path, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); return path }, c.emitEvent)
			}
			if state.Failed > 0 {
				state.State = "partial"
			}
			updateMonitor(func(h *defenseHealthReport) { h.Processes = state })
		} else {
			base = processBaseline{}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
