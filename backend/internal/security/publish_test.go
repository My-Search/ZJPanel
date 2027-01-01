package security

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

func localPolicy(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	cfg := &pkg.Config{NginxPrefix: dir, DataDir: dir, NginxBin: filepath.Join(dir, "absent")}
	s := New(cfg, nil, nginx.New(cfg), nil, nil)
	t.Cleanup(s.Close)
	return s
}

func TestPolicyCommitFailureRollsBack(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	p.RealIPEnabled = false
	p.RealIPFrom = []string{}
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	if err := s.loadPolicy(); err != nil || s.PolicyCopy().RealIPEnabled {
		t.Fatal("clearing trusted proxies must survive restart", err)
	}
	file := filepath.Join(s.cfg.NginxPrefix, nginx.SecurityIncludeRel)
	old, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟测试/重载完成后，持久化提交被拒绝。
	if err = os.Mkdir(s.policyPath()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	p.CCEnabled = true
	p.AutoBan = true
	p.Whitelist = append(p.Whitelist, "192.0.2.2")
	if err = s.SetPolicy(p); err == nil {
		t.Fatal("write failure not propagated")
	}
	after, err := os.ReadFile(file)
	auto, _, epoch := s.BanPolicy()
	if err != nil || !bytes.Equal(old, after) || s.PolicyCopy().CCEnabled || auto || epoch != 0 || s.isTrusted("192.0.2.2") {
		t.Fatal("file, memory, switch or trusted ranges changed after failed commit")
	}
}

func TestConcurrentBanAndPolicyChanges(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	p.AutoBan = true
	p.Observe = true
	p.CCEnabled = true
	p.CCBurst = 0
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 1; i <= 8; i++ {
		wg.Go(func() {
			ip := fmt.Sprintf("192.0.2.%d", i)
			out, err := s.BanResults([]BanRequest{{IP: ip, Minutes: 10}})
			if err != nil || out[ip] != "configured" {
				t.Errorf("observation: %v %v", out, err)
			}
		})
	}
	wg.Go(func() {
		if err := s.SetPolicy(p); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	if len(s.PolicyCopy().BlockIPs) != 8 {
		t.Fatal("lost concurrent changes")
	}
	_, inc, _ := s.render(&p)
	if strings.Contains(inc, "return 444") || !strings.Contains(inc, "limit_req zone=zjp_cc;") || strings.Contains(inc, "burst=0") {
		t.Fatal("observe bans must not disable global CC or render invalid burst=0")
	}
	panelInc := s.panelSecurityInclude(inc)
	if strings.Contains(panelInc, "edge-*.inc") || !strings.Contains(panelInc, "limit_req zone=zjp_cc;") {
		t.Fatalf("panel include should keep base security without Edge WAF: %s", panelInc)
	}
	p.BlockIPs = []Block{}
	if err := s.SetPolicy(p); err != nil || len(s.PolicyCopy().BlockIPs) != 0 {
		t.Fatal("explicit reset", err)
	}
}

func TestBanRetryUsesOriginalExpiry(t *testing.T) {
	s := localPolicy(t)
	p := s.PolicyCopy()
	p.AutoBan = true
	if err := s.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Minute)
	batch := []BanRequest{
		{IP: "192.0.2.1", Until: expiry, Minutes: 60},
		{IP: "192.0.2.2", Until: time.Now().Add(-time.Second), Minutes: 60},
	}
	out, err := s.BanResults(batch)
	if err != nil || out[batch[0].IP] != "configured" || out[batch[1].IP] != "cancelled" {
		t.Fatal(out, err)
	}
	if blocks := s.PolicyCopy().BlockIPs; len(blocks) != 1 || !blocks[0].Until.Equal(expiry) {
		t.Fatal(blocks)
	}
	out, err = s.BanResults(batch)
	if err != nil || out[batch[0].IP] != "existing" {
		t.Fatal(out, err)
	}
}

func TestDryRunDistinctAndOutOfOrder(t *testing.T) {
	s := localPolicy(t)
	now := time.Now()
	for i, v := range []struct {
		ip     string
		status int
		delay  time.Duration
	}{{"192.0.2.1", 200, 0}, {"192.0.2.1", 404, time.Second}, {"192.0.2.2", 201, time.Second}, {"203.0.113.2", 200, 0}, {"192.0.2.3", 200, 6 * time.Minute}} {
		s.ingest(logmap.Entry{IP: v.ip, Status: v.status, Time: now.Add(-v.delay), Site: fmt.Sprint(i)})
	}
	r, err := s.DryRun("ip", "192.0.2.0/24", "")
	if err != nil || r.Requests != 3 || r.OK != 2 || r.IPs != 2 || r.OKPct < 66 || r.OKPct > 67 {
		t.Fatal(r, err)
	}
	r, err = s.DryRun("ip", "192.0.2.1", "")
	if err != nil || r.Requests != 2 || r.IPs != 1 || r.OKPct != 50 {
		t.Fatal(r, err)
	}
}
