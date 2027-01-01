package waf

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

// 访问日志只是辅助信号。查询串和命中片段可能同时携带业务凭据，不把原始值复制到
// SQLite、滚动证据、告警和 API；规则测试不落盘，仍返回用户输入的匹配片段。
func sanitize(h Hit) Hit {
	if path, _, ok := strings.Cut(h.Path, "?"); ok {
		h.Path = path + "?…"
	}
	h.Snippet = ""
	h.UA = ""
	return h
}

type ledger struct {
	Offenses map[string]offense    `json:"offenses"`
	Pending  map[string]BanRequest `json:"pending"`
	Until    map[string]time.Time  `json:"until"`
}

func (s *Service) ledgerPath() string { return filepath.Join(s.cfg.DataDir, "waf", "disposition.json") }
func (s *Service) restoreBans() {
	data, err := os.ReadFile(s.ledgerPath())
	if os.IsNotExist(err) {
		return
	}
	var l ledger
	if err != nil || json.Unmarshal(data, &l) != nil {
		s.failedSaves.Add(1)
		slog.Warn("WAF 累犯状态不可读")
		return
	}
	for ip, o := range l.Offenses {
		s.offenses[ip] = &o
	}
	for ip, t := range l.Until {
		s.banned[ip] = t
	}
	dropped := false
	for ip, b := range l.Pending {
		// 内置规则必须携带完整证据数；旧版无证据待处理记录在加载时直接丢弃并立即落盘清理。
		if isBuiltin(b.RuleID) && b.Evidence < evidenceRequired {
			dropped = true
			continue
		}
		s.pend[ip] = b
	}
	s.prune(nowFunc())
	if dropped {
		s.saveBans()
	}
}

// 单一消费循环批量持久化，不在每条命中上写整个状态文件。
func (s *Service) saveBans() {
	s.mu.Lock()
	l := ledger{Offenses: map[string]offense{}, Pending: s.pend, Until: s.banned}
	for ip, o := range s.offenses {
		l.Offenses[ip] = *o
	}
	data, err := json.Marshal(l)
	s.mu.Unlock()
	path := s.ledgerPath()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0700)
	}
	if err == nil {
		err = os.WriteFile(path+".tmp", data, 0600)
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		s.failedSaves.Add(1)
		slog.Warn("WAF 累犯状态保存失败", "err", err)
	}
}

func (s *Service) settle(bans []BanRequest, results map[string]string, err error) {
	s.mu.Lock()
	if err != nil {
		if s.retryDelay == 0 {
			s.notifyMu.Lock()
			notify := s.notifyFn
			s.notifyMu.Unlock()
			if notify != nil {
				go notify(i18n.L("notify.waf.delivery.title", nil), i18n.L("notify.waf.delivery.body", map[string]any{"count": len(bans)}))
			}
		}
		s.retryDelay = min(time.Minute, max(2*time.Second, 2*s.retryDelay))
		s.retryAt = nowFunc().Add(s.retryDelay)
		slog.Warn("WAF 批量封禁下发失败", "err", err, "retry", s.retryDelay)
	} else {
		s.retryDelay = 0
		s.retryAt = time.Time{}
	}
	updates := map[string][]uint{}
	current := s.banPolicy()
	for _, b := range bans {
		if s.inFlight[b.key()] == b.BanEpoch {
			delete(s.inFlight, b.key())
		}
		status := results[b.key()]
		if status == "failed" && b.BanEpoch != current.epoch {
			// 旧下发返回时，同一目标可能已有新任务，不能把旧任务写回重试队列。
			status = "cancelled"
		}
		if status == "" {
			status = "unknown"
		}
		switch status {
		case "applied", "submitted", "configured":
			s.offenses[b.key()] = &offense{Count: b.Attempt, Last: b.At}
			s.banned[b.key()] = b.At.Add(time.Duration(b.Minutes) * time.Minute)
		case "failed":
			s.pend[b.key()] = b
		}
		if b.HitID != 0 {
			updates[status] = append(updates[status], b.HitID)
		}
	}
	s.mu.Unlock()
	for status, ids := range updates {
		s.updateOutcome(ids, status)
	}
	s.saveBans()
}

func (s *Service) updateOutcome(ids []uint, status string) {
	if len(ids) == 0 {
		return
	}
	if err := s.db.Model(&model.WafHit{}).Where("id IN ?", ids).Update("outcome", status).Error; err != nil {
		s.failedSaves.Add(1)
	}
}
