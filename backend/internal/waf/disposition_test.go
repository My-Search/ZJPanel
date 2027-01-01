package waf

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/model"
)

func recordConfirmed(s *Service, h Hit) {
	for i := range evidenceRequired {
		item := h
		item.Time = h.Time.Add(time.Duration(i+1-evidenceRequired) * time.Second)
		s.record([]Hit{item}, s.banPolicy())
	}
}

func TestDeliveryRecoveryPrivacyAndLadder(t *testing.T) {
	s, _ := newTestService(t)
	now := time.Now()
	hit := Hit{IP: "192.0.2.1", RuleID: "sqli", Site: "a.example.org", Action: ActionBlock, Time: now, Count: 1, Path: "/form?field=private_fixture", UA: "private_fixture", Snippet: "private_fixture"}
	recordConfirmed(s, hit)
	var stored model.WafHit
	if err := s.db.Last(&stored).Error; err != nil || stored.Outcome != "pending" || stored.Path != "/form?…" || stored.UA != "" || stored.Snippet != "" {
		t.Fatalf("unredacted hit or wrong state: %v", err)
	}
	calls := 0
	s.SetBanResults(func(bans []BanRequest) (map[string]string, error) { calls++; return nil, errors.New("reload failed") })
	s.flushBans()
	s.flushBans()
	if calls != 1 || s.Stat().Pending != 1 || s.Hits(HitFilter{})[0].Outcome != "failed" || len(s.offenses) != 0 {
		t.Fatal("failure must retry without advancing the ladder")
	}
	s.Close()
	for _, name := range []string{"disposition.json", "hits.jsonl"} {
		raw, err := os.ReadFile(filepath.Join(s.cfg.DataDir, "waf", name))
		if err != nil || strings.Contains(string(raw), "private_fixture") {
			t.Fatalf("redaction failed for %s: %v", name, err)
		}
	}
	restart := func() *Service {
		restored := New(s.cfg, nil, s.db)
		restored.settings = s.settings
		restored.rules = s.rules
		restored.restoreBans()
		t.Cleanup(restored.Close)
		return restored
	}
	retried := restart()
	retried.SetBanResults(func(bans []BanRequest) (map[string]string, error) {
		if len(bans) != 1 || bans[0].Minutes != 10 || bans[0].HitID != stored.ID {
			t.Fatal("retry does not match original hit")
		}
		return map[string]string{hit.IP: "applied"}, nil
	})
	retried.flushBans()
	if retried.Stat().Pending != 0 || retried.Hits(HitFilter{})[0].Outcome != "applied" {
		t.Fatal("missing confirmed delivery")
	}
	retried.Close()
	next := restart()
	hit.Time = now.Add(9*time.Minute + 55*time.Second)
	next.record([]Hit{hit}, next.banPolicy())
	if next.Stat().Pending != 0 {
		t.Fatal("duplicate while banned")
	}
	next.prune(now.Add(10*time.Minute + time.Second))
	hit.Time = now.Add(10*time.Minute + 4*time.Second)
	recordConfirmed(next, hit)
	if b := next.pend[hit.IP]; b.Minutes != 60 || b.Attempt != 2 {
		t.Fatalf("post-expiry hit merged or ladder reset: %+v", b)
	}
}

func TestLegacyPendingDroppedOnRestore(t *testing.T) {
	s, bans := newTestService(t)
	// 旧版待处理记录没有 Evidence：加载时直接丢弃并清理账本，不进入运行时下发队列。
	b := BanRequest{IP: "192.0.2.4", RuleID: CatSQLi, At: time.Now(), Minutes: 10, Attempt: 1}
	s.pend[b.IP] = b
	s.saveBans()
	clear(s.pend)
	s.restoreBans()
	if s.Stat().Pending != 0 {
		t.Fatal("旧待处理记录应在加载时丢弃")
	}
	s.flushBans()
	if len(*bans) != 0 || s.Stat().Pending != 0 || len(s.offenses) != 0 {
		t.Fatal("旧记录不能继续下发或升级阶梯")
	}
	raw, err := os.ReadFile(s.ledgerPath())
	if err != nil || strings.Contains(string(raw), "192.0.2.4") {
		t.Fatalf("清理后的账本仍含旧记录: %v", err)
	}
}

func TestEvidenceWriteFailureVisible(t *testing.T) {
	s, _ := newTestService(t)
	dir := filepath.Join(s.cfg.DataDir, "waf", "hits.jsonl")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s.record([]Hit{{IP: "192.0.2.2", Site: "a.example.org", RuleID: "sqli", Action: ActionObserve, Time: time.Now(), Count: 1}}, s.banPolicy())
	if s.Stat().StoreErrors != 1 || len(s.Hits(HitFilter{})) != 1 {
		t.Fatal("archive error should be visible without losing the database hit")
	}
}

func TestPendingRechecksPolicyAndSeparatesSites(t *testing.T) {
	s, calls := newTestService(t)
	h := Hit{IP: "192.0.2.3", RuleID: "sqli", Site: "a.example.org", Action: ActionBlock, Time: time.Now(), Count: 1}
	recordConfirmed(s, h)
	h.Site = "b.example.org"
	s.record([]Hit{h}, s.banPolicy())
	if s.Stat().Pending != 1 || len(s.Hits(HitFilter{})) != 3 {
		t.Fatal("merge only by IP for delivery, not for evidence")
	}
	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return false, false, 0 })
	s.flushBans()
	if len(*calls) != 0 || s.Stat().Pending != 0 || s.Hits(HitFilter{Site: "a.example.org"})[0].Outcome != "cancelled" {
		t.Fatal("late delivery after auto-ban disabled")
	}
}
