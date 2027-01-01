package waf

import (
	"net/url"
	"testing"
	"time"

	"zjpanel/backend/internal/wafdetect"
)

func TestPersistedLogEvidenceMatchesInlineRule(t *testing.T) {
	s, _ := newTestService(t)
	s.SetExceptions(17, nil)
	q := entry("192.0.2.12", "/editor?title=1%27+OR+1%3D1--", time.Now())
	q.Site, q.RequestID = "a.example.org", "1234567890abcdef1234567890abcdef"
	s.handle(q)
	rows := s.Hits(HitFilter{RequestID: q.RequestID, RuleID: "910200", Site: q.Site})
	if len(rows) != 1 {
		t.Fatalf("expected one exact match; got %d", len(rows))
	}
	h := rows[0]
	if h.Revision != 17 || h.Location != "query" || h.Param != "title" || h.Confidence != "high" || h.Outcome != "observe" || h.Path != "/editor?…" || h.Snippet != "" || h.UA != "" {
		t.Fatal("unredacted or inconsistent log evidence")
	}
}

func TestLogExceptionsAndDelivery(t *testing.T) {
	s, bans := newTestService(t)
	now := time.Now().Truncate(time.Second)
	check := func(sec int, site, arg string) {
		q := entry("192.0.2.12", "/edit%6Fr?"+arg+"=1%27+OR+1%3D1--", now.Add(time.Duration(sec)*time.Second))
		q.Site = site
		s.handle(q)
	}
	const site = "a.example.org"
	for i := range 3 {
		check(i, site, "text")
	}
	if s.Stat().Pending != 1 {
		t.Fatal("threshold not reached")
	}
	s.SetExceptions(4, wafdetect.Index([]wafdetect.Exception{{Site: site, Path: "/editor", Method: "GET", Rule: wafdetect.SQLi, Arg: "text", Location: "query"}}))
	s.flushBans()
	for i := range 3 {
		check(4+i, site, "text")
	}
	s.flushBans()
	if len(*bans) != 0 {
		t.Fatal("exception must cover pending delivery and new log entries")
	}
	for i := range 3 {
		check(7+i, site, "other")
	}
	s.flushBans()
	if len(*bans) != 1 {
		t.Fatal("sibling field must still be checked")
	}
}

func TestCustomBlockNotSubjectToBuiltinThreshold(t *testing.T) {
	s, bans := newTestService(t)
	if _, err := s.AddRule(Rule{Name: "custom", Pattern: "/reserved", Scope: []string{"url"}, Action: ActionBlock}); err != nil {
		t.Fatal(err)
	}
	s.handle(entry("192.0.2.22", "/reserved", time.Now()))
	s.flushBans()
	if len(*bans) != 1 {
		t.Fatalf("custom rule changed: %+v", *bans)
	}
}

func TestBusinessLogSignals(t *testing.T) {
	s, bans := newTestService(t)
	for _, v := range []string{"How to sleep (better)", "time.sleep(1)", "CONCAT(A1,B1)", "Java ProcessBuilder", "0xFF336699", "Order status; ID: 42", "订单咨询\nID: 12345", "name|id", "sleep(1)"} {
		for _, h := range s.Test(Request{Path: "/search?q=" + url.QueryEscape(v)}) {
			if h.Action != ActionObserve || h.Severity == SevHigh {
				t.Errorf("%q: %+v", v, h)
			}
		}
	}
	for _, path := range []string{"/index.php?cmd=list", "/assets/vendor/bundle.js", "/wp-admin/admin-ajax.php", "/photos/seashell.php"} {
		q := entry("192.0.2.1", path, time.Now())
		q.UA = "VegaReader/2.0"
		s.handle(q)
	}
	s.flushBans()
	if len(*bans) != 0 || len(s.Hits(HitFilter{})) != 0 {
		t.Fatalf("unexpected business hits: %+v", s.Hits(HitFilter{}))
	}
}

func TestIndependentLogEvidence(t *testing.T) {
	s, bans := newTestService(t)
	now := time.Now().Truncate(time.Second)
	feed := func(site string, sec int) {
		q := entry("192.0.2.10", "/search?q=1%27+OR+1%3D1--&more=1%27+OR+1%3D1--", now.Add(time.Duration(sec)*time.Second))
		q.Site = site
		s.handle(q)
		s.flushBans()
	}
	for _, sec := range []int{0, 0, 0, 61, 62} {
		feed("a.example.org", sec)
	}
	feed("b.example.org", 63)
	if len(*bans) != 0 {
		t.Fatalf("single, duplicate, stale or cross-site evidence triggered a ban: %v", *bans)
	}
	feed("a.example.org", 64)
	if len(*bans) != 1 || (*bans)[0].Minutes != 10 {
		t.Fatalf("repeated high confidence events: %v", *bans)
	}
}

func TestUnknownSiteOnlyObservesBuiltins(t *testing.T) {
	for _, site := range []string{"", "-", "_", "default"} {
		s, bans := newTestService(t)
		q := entry("192.0.2.22", "/search?q=1%27+OR+1%3D1--", time.Now())
		q.Site = site
		confirmedEntries(s, q)
		s.flushBans()
		if len(*bans) != 0 || len(s.Hits(HitFilter{})) == 0 {
			t.Errorf("站点标识 %q 不足以确认同一站点的重复攻击，应仅记录", site)
		}
	}
}

func TestSeparateDetectorEvidence(t *testing.T) {
	s, bans := newTestService(t)
	now := time.Now()
	// 910110 和 910230 在日志页都归入 lfi，但不是同一条检测规则。
	for i, path := range []string{"/download/%2e%2e/etc/passwd", "/download?file=../../etc/passwd", "/download/%2e%2e/etc/passwd"} {
		s.handle(entry("192.0.2.22", path, now.Add(time.Duration(i)*time.Second)))
	}
	s.flushBans()
	if len(*bans) != 0 {
		t.Fatal("不同检测规则的证据不能合并")
	}
	s.handle(entry("192.0.2.22", "/download/%2e%2e/etc/passwd", now.Add(3*time.Second)))
	s.flushBans()
	if len(*bans) != 1 {
		t.Fatal("同一检测规则三次独立命中后应申请封禁")
	}
}

func TestEvidenceReset(t *testing.T) {
	for _, change := range []string{"autoBan", "exceptions", "settings", "unavailable"} {
		t.Run(change, func(t *testing.T) {
			s, bans := newTestService(t)
			auto := true
			s.SetBanPolicyFunc(func() (bool, bool, uint64) { return auto, false, 0 })
			now := time.Now()
			feed := func(sec int) {
				s.handle(entry("192.0.2.22", "/search?q=1%27+OR+1%3D1--", now.Add(time.Duration(sec)*time.Second)))
				s.flushBans()
			}
			feed(0)
			feed(1)
			switch change {
			case "autoBan":
				auto = false
				feed(2)
				auto = true
			case "exceptions":
				s.SetExceptions(2, nil)
			case "settings":
				if err := s.SetSettings(s.View().Settings); err != nil {
					t.Fatal(err)
				}
			case "unavailable":
				s.ExceptionsUnavailable()
				for i := 2; i < 6; i++ {
					feed(i)
				}
				s.SetExceptions(3, nil)
			}
			feed(6)
			feed(7)
			if len(*bans) != 0 {
				t.Fatal("策略切换前的证据不应带入新窗口")
			}
			feed(8)
			if len(*bans) != 1 {
				t.Fatal("切换后应重新累计三次")
			}
		})
	}
}

func TestWeakSignalsCannotAccumulateIntoBan(t *testing.T) {
	s, bans := newTestService(t)
	now := time.Now()
	for i := range 25 {
		q := entry("192.0.2.21", "/search?q=sleep%281%29", now.Add(time.Duration(i)*time.Second))
		q.UA = "sqlmap/1.7.2"
		s.handle(q)
	}
	s.flushBans()
	if len(*bans) != 0 || len(s.Hits(HitFilter{})) == 0 {
		t.Fatal("expected only logged signals")
	}
	for _, h := range s.Hits(HitFilter{}) {
		if h.Action != ActionObserve || h.Severity == SevHigh {
			t.Fatal(h)
		}
	}
}
