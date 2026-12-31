package plugin

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/model"
)

// 进程状态与每个入口的业务健康独立。其他入口成功不能把持续失败的订阅标为正常。
type CallbackHealth struct {
	Name           string     `json:"name"`
	Calls          uint64     `json:"calls"`
	Failures       uint64     `json:"failures"`
	Consecutive    uint64     `json:"consecutive"`
	LastSuccess    *time.Time `json:"lastSuccess,omitempty"`
	LastFailure    *time.Time `json:"lastFailure,omitempty"`
	LastError      string     `json:"lastError,omitempty"`
	DurationMillis int64      `json:"durationMillis"`
}

type callbackTracker struct {
	mu     sync.Mutex
	byName map[string]CallbackHealth
}

func (h *callbackTracker) snapshot() (string, []CallbackHealth) {
	h.mu.Lock()
	defer h.mu.Unlock()
	status := "healthy"
	out := make([]CallbackHealth, 0, len(h.byName))
	for _, cb := range h.byName {
		if cb.Consecutive != 0 {
			status = "degraded"
		}
		out = append(out, cb)
	}
	slices.SortFunc(out, func(a, b CallbackHealth) int { return strings.Compare(a.Name, b.Name) })
	return status, out
}

// 错误串可能含事件数据、URL 或凭据，只记录可诊断的错误类别，不回显任意异常内容。
func callbackReason(err error) string {
	switch {
	case strings.Contains(err.Error(), "panic:"):
		return "panic"
	case errors.Is(err, io.EOF):
		return "worker exited"
	case err.Error() == "worker busy" || err.Error() == "RPC quota":
		return err.Error()
	case strings.HasPrefix(err.Error(), "HTTP "):
		return "HTTP error"
	default:
		return "callback error"
	}
}

func (c *ctxImpl) ReportCallback(name string, elapsed time.Duration, err error) {
	h := &c.rt.health
	h.mu.Lock()
	defer h.mu.Unlock()
	if !c.rt.active.Load() {
		return
	}
	if h.byName == nil {
		h.byName = map[string]CallbackHealth{}
	}
	now := time.Now()
	cb := h.byName[name]
	cb.Name, cb.DurationMillis = name, elapsed.Milliseconds()
	cb.Calls++
	if err == nil {
		if cb.Consecutive != 0 {
			c.mgr.record(c.id, name, "recovered")
		}
		cb.LastSuccess, cb.Consecutive = &now, 0
	} else {
		cb.Failures++
		cb.Consecutive++
		cb.LastFailure, cb.LastError = &now, callbackReason(err)
		c.rt.logs.add(name + ": " + cb.LastError)
		if cb.Consecutive == 1 {
			c.mgr.record(c.id, name, cb.LastError)
		}
	}
	h.byName[name] = cb
}

// 每个外部插件只保留最近 100 次状态变化，不对每一次成功调用写库。
func (m *Manager) record(id, kind, reason string) {
	err := m.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&model.PluginDiagnostic{PluginID: id, Kind: kind, Reason: reason}).Error; err != nil {
			return err
		}
		keep := tx.Model(&model.PluginDiagnostic{}).Select("id").Where("plugin_id = ?", id).Order("id DESC").Limit(100)
		return tx.Where("plugin_id = ? AND id NOT IN (?)", id, keep).Delete(&model.PluginDiagnostic{}).Error
	})
	if err != nil {
		slog.Warn("插件诊断写入失败", "plugin", id, "err", err)
	}
}

func (m *Manager) Diagnostics(id string) ([]model.PluginDiagnostic, error) {
	rows := []model.PluginDiagnostic{}
	err := m.db.Where("plugin_id = ?", id).Order("id DESC").Limit(100).Find(&rows).Error
	return rows, err
}

type RuntimeStatus struct {
	State     string     `json:"state"`
	BlockedBy string     `json:"blockedBy,omitempty"`
	Retries   int        `json:"retries,omitempty"`
	RetryAt   *time.Time `json:"retryAt,omitempty"`
}

func (m *Manager) setStatus(id string, status RuntimeStatus) {
	m.mu.Lock()
	if status.State == "" {
		delete(m.status, id)
	} else {
		m.status[id] = status
	}
	m.mu.Unlock()
}

func (m *Manager) runtimeStatus(id string) RuntimeStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status[id]
}
