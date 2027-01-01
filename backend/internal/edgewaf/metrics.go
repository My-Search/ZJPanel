package edgewaf

import (
	"os"
	"sort"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

type workerCounters struct {
	events, receipts, missedResponses, responses, truncated atomic.Uint64
	traffic                                                 [61]secondCount // under worker.mu
}
type secondCount struct {
	at                      int64
	checks, allowed, failed int
}

type RuntimeStats struct {
	QPS             float64     `json:"qps"`
	AllowPercent    float64     `json:"allowPercent"`
	TimeoutPercent  float64     `json:"timeoutPercent"`
	CPU             float64     `json:"cpu"`
	RSS             uint64      `json:"rss"`
	DroppedEvents   uint64      `json:"droppedEvents"`
	DroppedReceipts uint64      `json:"droppedReceipts"`
	MissedResponses uint64      `json:"missedResponses"`
	Responses       uint64      `json:"responses"`
	Truncated       uint64      `json:"truncated"`
	Rules           []RuleStats `json:"rules,omitempty"`
}
type RuleStats struct {
	Revision uint   `json:"revision"`
	Name     string `json:"name"`
	Checks   uint64 `json:"checks"`
	Matches  uint64 `json:"matches"`
	Nanos    uint64 `json:"nanos"`
}

func (m *workerCounters) record(t time.Time, d Decision) {
	sec := t.Unix()
	v := &m.traffic[sec%61]
	if v.at != sec {
		*v = secondCount{at: sec}
	}
	v.checks++
	if d.Code == 0 {
		v.allowed++
	}
	if d.Event.Reason == "budget" {
		v.failed++
	}
}
func (w *worker) stats() RuntimeStats {
	m := &w.metrics
	s := RuntimeStats{DroppedEvents: m.events.Load(), DroppedReceipts: m.receipts.Load(), MissedResponses: m.missedResponses.Load(), Responses: m.responses.Load(), Truncated: m.truncated.Load()}
	now := time.Now().Unix()
	var total, allowed, failed int
	w.mu.Lock()
	for _, v := range m.traffic {
		if v.at >= now-60 && v.at < now {
			total += v.checks
			allowed += v.allowed
			failed += v.failed
		}
	}
	for rev, snap := range w.cache {
		for _, r := range snap.e.rules {
			s.Rules = append(s.Rules, RuleStats{rev, r.label(), r.meter.checks.Load(), r.meter.matches.Load(), r.meter.nanos.Load()})
		}
	}
	sort.Slice(s.Rules, func(i, j int) bool {
		if s.Rules[i].Revision != s.Rules[j].Revision {
			return s.Rules[i].Revision < s.Rules[j].Revision
		}
		return s.Rules[i].Name < s.Rules[j].Name
	})
	w.mu.Unlock()
	s.QPS = float64(total) / 60
	if total > 0 {
		s.AllowPercent = 100 * float64(allowed) / float64(total)
		s.TimeoutPercent = 100 * float64(failed) / float64(total)
	}
	// 仅在运维查询时读取本进程，不在请求路径采样 /proc。
	if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
		if mem, err := p.MemoryInfo(); err == nil {
			s.RSS = mem.RSS
		}
		s.CPU, _ = p.CPUPercent()
	}
	return s
}
func (w *worker) enqueue(ev Event) {
	select {
	case w.stream.queue <- ev:
	case <-time.After(25 * time.Millisecond):
		w.metrics.events.Add(1)
		w.stream.failures.Add(1)
		w.overloads.Add(1)
	}
}
