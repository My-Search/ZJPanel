package waf

import (
	"errors"
	"testing"
	"time"
)

func TestScopeSwitchSeparatesEvidence(t *testing.T) {
	s, bans := newTestService(t)
	scoped := true
	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, scoped, 0 })
	now := time.Now().Truncate(time.Second)
	for i := range 3 {
		scoped = i < 2
		s.record([]Hit{{IP: "192.0.2.23", Site: "a.example.org", RuleID: CatSQLi, Action: ActionBlock, Time: now.Add(time.Duration(i) * time.Second)}}, s.banPolicy())
	}
	s.flushBans()
	if len(*bans) != 0 {
		t.Fatal("a global action cannot use evidence collected for scoped bans")
	}
}

func TestScopeRoundTripCancelsPendingAndEvidence(t *testing.T) {
	s, bans := newTestService(t)
	epoch := uint64(1)
	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, epoch != 2, epoch })
	now := time.Now().Truncate(time.Second)
	feed := func(ip string, sec int) {
		s.record([]Hit{{IP: ip, Site: "a.example.org", RuleID: CatSQLi, Action: ActionBlock, Time: now.Add(time.Duration(sec) * time.Second)}}, s.banPolicy())
	}
	for i := range 3 {
		feed("192.0.2.23", i)
	}
	feed("192.0.2.24", 0)
	feed("192.0.2.24", 1)
	if s.Stat().Pending != 1 {
		t.Fatal("expected a queued ban")
	}
	epoch = 2
	feed("192.0.2.24", 2)
	epoch = 3
	feed("192.0.2.24", 3)
	s.flushBans()
	if len(*bans) != 0 || s.Stat().Pending != 0 || len(s.offenses) != 0 {
		t.Fatal("old queue or evidence reused after returning to site scope", *bans)
	}
	feed("192.0.2.24", 4)
	feed("192.0.2.24", 5)
	s.flushBans()
	if len(*bans) != 1 || (*bans)[0].IP != "192.0.2.24" || (*bans)[0].Site != "a.example.org" {
		t.Fatal("new evidence must be counted independently", *bans)
	}
}

func TestScopeChangeDuringDeliveryDoesNotSwallowNewHits(t *testing.T) {
	for _, stage := range []string{"queued", "delivering", "failed"} {
		t.Run(stage, func(t *testing.T) {
			s, _ := newTestService(t)
			epoch := uint64(1)
			s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, true, epoch })
			h := Hit{IP: "192.0.2.25", Site: "a.example.org", RuleID: CatSQLi, Action: ActionBlock, Time: time.Now()}
			recordConfirmed(s, h)
			switchAndFeed := func() {
				// 两次发布之间没有日志，目标站点和地址都没变。
				epoch += 2
				h.Time = h.Time.Add(3 * time.Second)
				recordConfirmed(s, h)
			}
			if stage == "queued" {
				switchAndFeed()
			}
			delivered := 0
			s.SetBanResults(func(reqs []BanRequest) (map[string]string, error) {
				b := reqs[0]
				if b.BanEpoch == 1 && stage != "queued" {
					switchAndFeed()
					if stage == "failed" {
						return nil, errors.New("previous delivery failed")
					}
					return map[string]string{b.key(): "cancelled"}, nil
				}
				if b.BanEpoch != 3 || b.Attempt != 1 {
					t.Fatal("unexpected delivery", b)
				}
				delivered++
				return map[string]string{b.key(): "configured"}, nil
			})
			s.flushBans()
			s.flushBans()
			outcomes := map[string]int{}
			for _, row := range s.Hits(HitFilter{IP: h.IP}) {
				outcomes[row.Outcome]++
			}
			if delivered != 1 || s.Stat().Pending != 0 || outcomes["cancelled"] != 1 || outcomes["configured"] != 1 {
				t.Fatal("each version must settle its own hit", delivered, outcomes)
			}
		})
	}
}

func TestRestoredBansRequireCurrentEpoch(t *testing.T) {
	for _, changed := range []bool{false, true} {
		s, bans := newTestService(t)
		epoch := uint64(9)
		s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, true, epoch })
		h := Hit{IP: "192.0.2.7", Site: "a.example.org", RuleID: CatSQLi, Action: ActionBlock, Time: time.Now()}
		recordConfirmed(s, h)
		s.saveBans()
		clear(s.pend)
		if changed {
			epoch += 2
		}
		s.restoreBans()
		s.flushBans()
		rows := s.Hits(HitFilter{IP: h.IP})
		if len(rows) == 0 || s.Stat().Pending != 0 {
			t.Fatal("missing restored task outcome")
		}
		if changed {
			if len(*bans) != 0 || rows[0].Outcome != "cancelled" {
				t.Fatal("old task revived after restart")
			}
		} else if len(*bans) != 1 || (*bans)[0].BanEpoch != epoch || rows[0].Outcome != "submitted" {
			t.Fatal("valid task lost after restart")
		}
	}
}

func TestScopedDelivery(t *testing.T) {
	s, bans := newTestService(t)
	scoped := true
	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, scoped, 0 })
	if _, err := s.AddRule(Rule{Name: "custom", Pattern: "/reserved", Scope: []string{"url"}, Action: ActionBlock}); err != nil {
		t.Fatal(err)
	}
	q := entry("192.0.2.22", "/reserved", time.Now())
	for _, name := range []string{"default", "a.example.org", "b.example.org"} {
		q.Site = name
		s.handle(q)
	}
	s.flushBans()
	if len(*bans) != 2 || (*bans)[0].Site == (*bans)[1].Site || len(s.offenses) != 2 {
		t.Fatal(*bans)
	}
	q.Site = "c.example.org"
	s.handle(q)
	scoped = false
	s.flushBans()
	if len(*bans) != 2 {
		t.Fatal("queued site ban became global")
	}
}
