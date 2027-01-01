package security

import (
	"testing"
	"time"

	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/pkg"
)

func TestBehaviorBanGuards(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for _, name := range []string{"same second", "login succeeded", "unknown site", "observe only"} {
		t.Run(name, func(t *testing.T) {
			s := New(&pkg.Config{DataDir: t.TempDir()}, nil, nil, nil, nil)
			s.view.AutoBan = name != "observe only"
			e := logmap.Entry{Site: "a.example.org", IP: "192.0.2.4", Method: "POST", Path: "/api/login?next=/", Status: 401, Time: now}
			if name == "unknown site" {
				e.Site = "default" // 旧 combined 日志没有 srv 字段
			}
			for i := range 20 {
				if name != "same second" {
					e.Time = now.Add(time.Duration(i-20) * time.Second)
				}
				s.ingest(e)
			}
			if name == "login succeeded" {
				e.Time, e.Status = now, 200
				s.ingest(e)
			}
			s.view.AutoBan = true
			if bans := s.detect(s.window(now), L4Stat{}, now); len(bans) != 0 {
				t.Fatal("缺少独立高置信证据，不应自动封禁")
			}
			if (len(s.events) > 0) != (name != "login succeeded") {
				t.Fatalf("登录异常告警数量不符合预期: %d", len(s.events))
			}
		})
	}
}

func TestBehaviorEvidence(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for _, v := range []struct {
		name, method      string
		paths             []string
		status            int
		split, alert, ban bool
	}{
		{"WordPress AJAX", "POST", []string{"/wp-admin/admin-ajax.php"}, 200, false, false, false},
		{"vendor scripts", "GET", []string{"/assets/vendor/main.js"}, 200, false, false, false},
		{"missing static asset", "GET", []string{"/assets/vendor/main.js"}, 404, false, false, false},
		{"author ACL", "POST", []string{"/api/authors"}, 403, false, false, false},
		{"login page", "GET", []string{"/login"}, 403, false, false, false},
		{"one missing URL with retries", "GET", []string{"/.env"}, 404, false, false, false},
		{"distinct failed probes", "GET", []string{"/.env", "/.git/config", "/wp-config.php", "/etc/passwd", "/web.config"}, 404, false, true, true},
		{"separate sites", "POST", []string{"/login"}, 401, true, true, false},
		{"login forbidden", "POST", []string{"/login"}, 403, false, true, false},
		{"repeated denied credentials", "POST", []string{"/login"}, 401, false, true, true},
	} {
		t.Run(v.name, func(t *testing.T) {
			s := New(&pkg.Config{DataDir: t.TempDir()}, nil, nil, nil, nil)
			s.view.AutoBan = true
			for i := range 20 {
				site := "a.example.org"
				if v.split && i%2 == 1 {
					site = "b.example.org"
				}
				s.ingest(logmap.Entry{Site: site, IP: "192.0.2.4", Method: v.method, Path: v.paths[i%len(v.paths)], Status: v.status, Time: now.Add(time.Duration(i-19) * time.Second)})
			}
			bans := s.detect(s.window(now), L4Stat{}, now)
			if (len(s.events) > 0) != v.alert || (len(bans) > 0) != v.ban {
				t.Fatalf("events=%d bans=%d", len(s.events), len(bans))
			}
		})
	}
}
