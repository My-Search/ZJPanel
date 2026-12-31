package edgewaf

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

// Health 只返回运行指标。轮询不会读取站点文件，也不会用新策略覆盖正在编辑的草稿。
type Health struct {
	Revision   uint         `json:"revision"`
	Running    uint         `json:"running"`
	Configured bool         `json:"configured"`
	Active     bool         `json:"active"`
	Ready      bool         `json:"ready"`
	Worker     WorkerHealth `json:"worker"`
}

func (m *Manager) health(id uint, c Config) Health {
	h := Health{Revision: id, Configured: m.cfg.WAFSocket != "", Active: len(c.activeProfiles()) != 0}
	if h.Configured {
		line, _ := command(m.cfg.WAFSocket, "health", time.Second)
		_ = json.Unmarshal([]byte(line), &h.Worker)
		h.Running = m.running()
	}
	h.Ready = h.Configured && h.Running == h.Revision && !h.Worker.WriteFailed &&
		(!h.Active || h.Worker.Online && slices.Contains(h.Worker.Loaded, h.Revision))
	return h
}

func (m *Manager) Health() (Health, error) {
	id, c, err := m.current()
	if err != nil {
		return Health{}, err
	}
	return m.health(id, c), nil
}

// 连续两轮异常才发一次告警，避免正常重载短暂的版本交叠引起告警风暴。
func (m *Manager) Monitor(ctx context.Context, notify func(recovered bool)) {
	if m.cfg.WAFSocket == "" {
		return
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			h, err := m.Health()
			if err != nil || !h.Ready {
				failures++
				if failures == 2 {
					notify(false)
				}
			} else {
				if failures >= 2 {
					notify(true)
				}
				failures = 0
			}
		}
	}
}
