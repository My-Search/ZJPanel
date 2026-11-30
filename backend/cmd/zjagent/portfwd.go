package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"zjpanel/backend/internal/portforward"
)

var (
	pfOnce sync.Once
	pfMgr  *portforward.Manager

	pfReporterMu sync.RWMutex
	pfReporter   func(portforward.Event)
)

func setPortForwardEventReporter(fn func(portforward.Event)) {
	pfReporterMu.Lock()
	pfReporter = fn
	pfReporterMu.Unlock()
}

func reportPortForwardEvent(ev portforward.Event) {
	pfReporterMu.RLock()
	fn := pfReporter
	pfReporterMu.RUnlock()
	if fn != nil {
		fn(ev)
	}
}

type pfAllowSyncer struct{}

func (pfAllowSyncer) SyncPortForwardAllows(ctx context.Context, rules []portforward.AllowRule) error {
	script := portforward.PFAllowScript(rules)
	if err := firewallRunner().SyncPFAllow(script); err != nil {
		return fmt.Errorf("刷新 pf_allow 失败: %w", err)
	}
	return nil
}

func portForwardManager() *portforward.Manager {
	pfOnce.Do(func() {
		pfMgr = portforward.NewManager(filepath.Join(stateDir, "portfwd-state.json"), pfAllowSyncer{})
		pfMgr.SetReporter(reportPortForwardEvent)
	})
	return pfMgr
}

// restorePortForwardsOnBoot 在连面板前恢复上次已应用的 listener。
// 面板宕机 + 主机重启时，端口映射不能随 Agent 进程一起消失。
func restorePortForwardsOnBoot() {
	if err := portForwardManager().Restore(context.Background()); err != nil {
		logf("恢复端口转发失败: %v", err)
	}
}

func refreshPortForwardAllows() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return portForwardManager().SyncAllows(ctx)
}

func portfwdApplyCmd(p map[string]any) (bool, string) {
	raw, _ := json.Marshal(p)
	var req struct {
		Revision int64              `json:"revision"`
		Specs    []portforward.Spec `json:"specs"`
		Force    bool               `json:"force"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return false, "参数格式错误: " + err.Error()
	}
	st, err := portForwardManager().Apply(context.Background(), req.Revision, req.Specs, req.Force)
	if err != nil {
		st.LastError = err.Error()
		if len(st.Listeners) == 0 {
			st.Status = portforward.StatusFailed
		}
	}
	b, _ := json.Marshal(st)
	return true, string(b)
}

func portfwdStatusCmd(_ map[string]any) (bool, string) {
	st, err := portForwardManager().Status(context.Background())
	if err != nil {
		return false, err.Error()
	}
	b, _ := json.Marshal(st)
	return true, string(b)
}
