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

func lossCount(w WorkerHealth) uint64 {
	return w.DroppedEvents + w.DroppedReceipts + w.MissedResponses + w.Truncated
}

// monitorState 将健康轮询转换为去重的告警/恢复通知。事件或回执丢失立即告警，
// 运行状态异常仍需连续两轮确认，避免正常重载期间的版本交叠触发告警风暴。
type monitorState struct {
	failures int
	alerted  bool
	loss     uint64
}

func (s *monitorState) observe(h Health, err error) *bool {
	bad := err != nil || !h.Ready
	lost := false
	if err == nil && h.Configured {
		current := lossCount(h.Worker)
		switch {
		case current < s.loss:
			s.loss = current
		case current > s.loss:
			lost = true
			s.loss = current
		}
	}
	if bad {
		s.failures++
	} else {
		s.failures = 0
	}
	if lost || s.failures >= 2 {
		if !s.alerted {
			s.alerted = true
			value := false
			return &value
		}
		return nil
	}
	if !bad && !lost && s.alerted {
		s.alerted = false
		value := true
		return &value
	}
	return nil
}

// Monitor 连续两轮异常或出现事件丢失时告警，恢复后发送一次恢复通知。
func (m *Manager) Monitor(ctx context.Context, notify func(recovered bool)) {
	if m.cfg.WAFSocket == "" {
		return
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var state monitorState
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			h, err := m.Health()
			if value := state.observe(h, err); value != nil {
				notify(*value)
			}
		}
	}
}
