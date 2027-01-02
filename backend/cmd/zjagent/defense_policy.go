package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/pkg"
)

type defenseHealthReport = agentproto.DefenseHealth
type defensePolicy = agentproto.DefensePolicy
type sshRules = agentproto.SSHRules

func defaultDefensePolicy() defensePolicy { return agentproto.DefaultDefensePolicy() }

var (
	polMu         sync.Mutex
	polCur        defensePolicy
	polLoaded     bool
	polError      string
	policyChanged = make(chan struct{}, 1)
	monitorMu     sync.Mutex
	monitor       agentproto.DefenseHealth
)

// 先同步临时文件，再原子替换；任何失败都保留原有策略与内存版本。
func writePrivate(name string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".defense-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

func readPolicy() (defensePolicy, error) {
	var p defensePolicy
	b, err := os.ReadFile(defensePath)
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(b, &p); err != nil {
		return p, err
	}
	return p, p.Normalize()
}

func currentPolicy() defensePolicy {
	polMu.Lock()
	defer polMu.Unlock()
	if !polLoaded {
		p, err := readPolicy()
		if err != nil {
			// 首次接入或文件损坏时不能在未知白名单下自动封禁。
			p = defaultDefensePolicy()
			p.SSH.AutoBan = false
			polError = "unverified"
		}
		polCur = p
		polLoaded = true
	}
	return polCur
}

func applyPolicy(p defensePolicy, expected string) error {
	if err := p.Normalize(); err != nil {
		return err
	}
	if expected != "" && p.Hash() != expected {
		return fmt.Errorf("policy.hash")
	}
	polMu.Lock()
	defer polMu.Unlock()
	if old, err := readPolicy(); err != nil || old.Hash() != p.Hash() {
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if err = writePrivate(defensePath, b); err != nil {
			polError = "write"
			return err
		}
		got, err := readPolicy()
		if err != nil || got.Hash() != p.Hash() {
			polError = "verify"
			return fmt.Errorf("policy.verify")
		}
	}
	changed := !polLoaded || p.Hash() != polCur.Hash()
	polCur = p
	polLoaded = true
	polError = ""
	if changed {
		select {
		case policyChanged <- struct{}{}:
		default:
		}
	}
	return nil
}

func defensePolicyCmd(params map[string]any) (bool, string) {
	var p defensePolicy
	b, err := json.Marshal(params)
	if err != nil {
		return false, err.Error()
	}
	if err = json.Unmarshal(b, &p); err != nil {
		return false, err.Error()
	}
	hash := str(params["hash"])
	if err = applyPolicy(p, hash); err != nil {
		return false, err.Error()
	}
	if hash == "" {
		return true, "主动防御策略已生效"
	} // 旧面板
	ack, _ := json.Marshal(agentproto.DefenseHealth{Revision: p.Revision, Hash: hash, Persisted: true, Enabled: p.Enabled})
	return true, string(ack)
}

func updateMonitor(fn func(*agentproto.DefenseHealth)) {
	monitorMu.Lock()
	defer monitorMu.Unlock()
	fn(&monitor)
}

func (c *client) defenseHealth() agentproto.DefenseHealth {
	p := currentPolicy()
	monitorMu.Lock()
	h := monitor
	monitorMu.Unlock()
	h.Enabled = p.Enabled
	h.Revision = p.Revision
	h.Hash = p.Hash()
	polMu.Lock()
	disk, err := readPolicy()
	h.Persisted = err == nil && disk.Hash() == h.Hash
	h.Error = polError
	polMu.Unlock()
	h.Backlog, h.Lost = c.outbox.stats()
	if !p.Enabled {
		h.LogStatus = "disabled"
	}
	if !p.Enabled || !p.SSH.AutoBan {
		h.BanStatus = "disabled"
	}
	checkMonitor := func(m *agentproto.MonitorStatus, enabled bool) {
		switch {
		case !p.Enabled || !enabled:
			*m = agentproto.MonitorStatus{State: "disabled"}
		case m.Time == 0:
			m.State = "starting"
		case time.Since(time.Unix(m.Time, 0)) > time.Minute:
			m.State = "stale"
		}
	}
	checkMonitor(&h.Files, p.Files)
	checkMonitor(&h.Processes, p.Processes)
	hp := currentHoneypotStatus()
	h.Honeypot = &hp
	return h
}

func probeEnforcement(ctx context.Context) {
	p := currentPolicy()
	state := "disabled"
	if p.Enabled && p.SSH.AutoBan {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		// 只读检查权限，表由首次封禁创建。不能因二进制存在就报告可用。
		if err := pkg.CommandContext(ctx, "nft", "list", "tables").Run(); err != nil {
			state = "error"
		} else {
			state = "ready"
		}
	}
	updateMonitor(func(h *agentproto.DefenseHealth) { h.BanStatus = state })
}

func startDefense(ctx context.Context, c *client) {
	go c.monitorFiles(ctx)
	go c.monitorProcesses(ctx)
	go func() {
		tk := time.NewTicker(time.Minute)
		defer tk.Stop()
		for {
			probeEnforcement(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
		}
	}()
	tr := newAttackTracker()
	var stop context.CancelFunc
	lines := make(chan string, 128)
	start := func() {
		if stop != nil {
			stop()
		}
		// 不能把上一版策略积累的计数带入新阈值或重新启用后的窗口。
		tr = newAttackTracker()
		lines = make(chan string, 128)
		if currentPolicy().Enabled {
			var run context.Context
			run, stop = context.WithCancel(ctx)
			go streamSSH(run, lines)
		}
	}
	start()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	gc := time.NewTicker(time.Minute)
	defer gc.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-policyChanged:
			start()
			probeEnforcement(ctx)
		case line := <-lines:
			tr.sshLine(line, c.emitEvent)
		case <-gc.C:
			tr.gc()
		}
	}
}

// writeIfChanged 避免没有变化的周期巡检不断刷盘。
func writeIfChanged(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(name); err == nil && bytes.Equal(old, b) {
		return nil
	}
	return writePrivate(name, b)
}
