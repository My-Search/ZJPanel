package security

import (
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/logmap"
)

func TestSiteDryRunUsesExactTraffic(t *testing.T) {
	s := localPolicy(t)
	const ip = "192.0.2.4"
	now := time.Now()
	for _, site := range []string{"a.example.org", "b.example.org", "a.example.org"} {
		status := 200
		if site == "b.example.org" {
			status = 404
		}
		s.ingest(logmap.Entry{Time: now, IP: ip, Site: site, Status: status})
	}
	for _, tt := range []struct {
		site  string
		n, ok int64
	}{{"", 3, 2}, {"a.example.org", 2, 2}, {"b.example.org", 1, 0}} {
		res, err := s.DryRun("ip", ip, tt.site)
		if err != nil || res.IPs != 1 || res.Requests != tt.n || res.OK != tt.ok {
			t.Fatalf("%s: %+v, %v", tt.site, res, err)
		}
	}
	if _, err := s.DryRun("ip", ip, "-"); err == nil {
		t.Fatal("unknown site must not be previewed globally")
	}
}

func TestBehaviorDedupAndScopeSwitch(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	p.AutoBan, p.SiteAutoBan = true, true
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	for _, site := range []string{"a.example.org", "b.example.org"} {
		for i := range 20 {
			s.ingest(logmap.Entry{Site: site, IP: "192.0.2.4", Method: "POST", Path: "/login", Status: 401, Time: now.Add(time.Duration(i-19) * time.Second)})
		}
	}
	if bans := s.detect(s.window(now), L4Stat{}, now); len(bans) != 2 || bans[0].Site == bans[1].Site {
		t.Fatal("same source on two sites must result in independent actions", bans)
	}
	p.SiteAutoBan = false
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	if bans := s.detect(s.window(now), L4Stat{}, now); len(bans) != 0 {
		t.Fatal("previous site evidence became a global ban", bans)
	}
}

func TestBehaviorScopeRoundTrip(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	p.AutoBan = true
	setScope := func(scoped bool) {
		t.Helper()
		p.SiteAutoBan = scoped
		if err := s.SetPolicy(p); err != nil {
			t.Fatal(err)
		}
	}
	setScope(true)
	now := time.Now().Truncate(time.Second)
	feed := func(n int) {
		for i := range n {
			s.ingest(logmap.Entry{Site: "a.example.org", IP: "192.0.2.4", Method: "POST", Path: "/login", Status: 401, Time: now.Add(time.Duration(i%3) * time.Second)})
		}
	}
	feed(20)
	queued := s.detect(s.window(now.Add(2*time.Second)), L4Stat{}, now)
	if len(queued) != 1 {
		t.Fatal("expected one scoped task")
	}
	setScope(false)
	setScope(true)
	if err := s.BlockBatch(queued); err != nil || len(s.PolicyCopy().BlockIPs) != 0 {
		t.Error("an old task survived two scope changes", err)
	}
	// 同秒切换也不得混用证据；新请求不必等旧窗口过期才能触发处置。
	feed(19)
	if bans := s.detect(s.window(now.Add(2*time.Second)), L4Stat{}, now); len(bans) != 0 {
		t.Fatal("old requests counted towards the new scope", bans)
	}
	feed(1)
	if bans := s.detect(s.window(now.Add(2*time.Second)), L4Stat{}, now); len(bans) != 1 || bans[0].Site != "a.example.org" {
		t.Fatal("old evidence suppressed fresh requests", bans)
	}
}

func TestAutoBanEpochOnlyChangesOnCommittedSwitch(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	p.AutoBan, p.SiteAutoBan = true, true
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	_, _, initial := s.BanPolicy()
	p.BanEpoch = initial + 42 // 请求中的版本不可信，普通保存也不应取消待处理任务。
	p.CCRate++
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	if _, _, epoch := s.BanPolicy(); epoch != initial {
		t.Fatal("unrelated settings changed the auto-ban epoch")
	}
	for _, enabled := range []bool{false, true} {
		p.AutoBan = enabled
		if err := s.SetPolicy(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.loadPolicy(); err != nil {
		t.Fatal(err)
	}
	on, scoped, current := s.BanPolicy()
	if !on || !scoped || current != initial+2 {
		t.Fatal("committed scope not restored", on, scoped, current)
	}
	const site = "a.example.org"
	results, err := s.BanResults([]BanRequest{
		{BanEpoch: &initial, IP: "192.0.2.4", Site: site, Minutes: 5},
		{BanEpoch: &current, IP: "192.0.2.5", Site: site, Minutes: 5},
	})
	if err != nil || results[site+"|192.0.2.4"] != "cancelled" || results[site+"|192.0.2.5"] != "configured" {
		t.Fatal(results, err)
	}
}

func TestSiteBansDoNotWiden(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	const ip = "192.0.2.9"
	p.AutoBan = true
	p.SiteAutoBan = true
	p.RealIPEnabled = false
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	got, err := s.BanResults([]BanRequest{{IP: ip, Site: "a.example.org", Minutes: 5}, {IP: ip, Site: "b.example.org", Minutes: 5}, {IP: ip, Minutes: 5}})
	_, scoped, _ := s.BanPolicy()
	if err != nil || len(got) != 3 || got[ip] != "cancelled" || !scoped {
		t.Fatal(got, err)
	}
	if err = s.UnblockSiteIP("a.example.org", ip); err != nil {
		t.Fatal(err)
	}
	p = s.PolicyCopy()
	conf, inc, _ := s.render(&p)
	if !strings.Contains(inc, "$zjp_site_blocked") || strings.Contains(conf, ip+"/32") || strings.Contains(conf, "a.example.org|") || !strings.Contains(conf, "b.example.org|"+ip) {
		t.Fatal("scope not isolated")
	}
	p.SiteAutoBan = false
	if err = s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	got, err = s.BanResults([]BanRequest{{IP: ip, Site: "b.example.org", Minutes: 10}})
	if err != nil || got["b.example.org|"+ip] != "cancelled" || len(s.PolicyCopy().BlockIPs) != 1 {
		t.Fatal(got, err)
	}
	if err = s.BlockSiteIP("bad;site", ip, 1, ""); err == nil {
		t.Fatal("invalid site accepted")
	}
}
