package waf

import (
	"time"

	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/wafdetect"
)

// Nginx 访问日志精确到秒。同秒的多参数、规则重复和重复采集不能充当独立证据。
const (
	evidenceRequired = 3
	evidenceWindow   = time.Minute
	maxEvidenceKeys  = 100_000
)

type logPolicy struct {
	revision    uint
	exceptions  wafdetect.Exceptions
	unavailable bool
}

func (s *Service) SetExceptions(revision uint, exceptions wafdetect.Exceptions) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policy = logPolicy{revision: revision, exceptions: exceptions}
	clear(s.evidence)
}

func (s *Service) ExceptionsUnavailable() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policy.unavailable = true
	clear(s.evidence)
}

type evidenceKey struct {
	site, ip, rule string
	detector       int
}

type observations struct {
	seconds [evidenceRequired]int64
	n       int
}

// 只保存时间戳，不保留 URI、参数和正文。时间以访问日志为准，处理乱序时也不延长窗口。
func (o *observations) add(sec int64) bool {
	if o.n > 0 && sec < o.seconds[o.n-1] {
		return false
	}
	start := 0
	for start < o.n && sec-o.seconds[start] >= int64(evidenceWindow/time.Second) {
		start++
	}
	o.n = copy(o.seconds[:], o.seconds[start:o.n])
	if o.n == 0 || sec != o.seconds[o.n-1] {
		o.seconds[o.n] = sec
		o.n++
	}
	return o.n == evidenceRequired
}

// 持有 s.mu。只让当前策略下启用拦截的强信号进入独立证据窗口。
// 管理员主动编写的自定义规则继续按其指定动作执行。
func (s *Service) confirmed(h Hit) bool {
	if !isBuiltin(h.RuleID) {
		return true
	}
	if s.policy.unavailable || h.Revision != s.policy.revision || !logmap.KnownSite(h.Site) || h.IP == "" || h.IP == "-" {
		return false
	}
	key := evidenceKey{h.Site, h.IP, h.RuleID, h.Detector}
	o := s.evidence[key]
	if o.n == 0 && len(s.evidence) >= maxEvidenceKeys {
		return false
	}
	if o.add(h.Time.Unix()) {
		delete(s.evidence, key)
		return true
	}
	if s.evidence == nil {
		s.evidence = make(map[evidenceKey]observations)
	}
	s.evidence[key] = o
	return false
}

func (s *Service) pruneEvidence(now time.Time) {
	if s.evidencePolicy != s.banPolicy() {
		clear(s.evidence)
		return
	}
	cut := now.Add(-evidenceWindow).Unix()
	for k, o := range s.evidence {
		if o.seconds[o.n-1] <= cut {
			delete(s.evidence, k)
		}
	}
}
