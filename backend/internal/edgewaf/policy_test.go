package edgewaf

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/logmap"
)

// 用无害的文案标记模拟参数误报，以真实 SecLang 执行验证例外边界。
func fixtureBundle(t *testing.T, dir string) string {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"crs-setup.conf.example":                     "# fixture\n",
		"rules/REQUEST-949-BLOCKING-EVALUATION.conf": `SecRule ARGS "@streq example-title" "id:941100,phase:2,log,deny,status:403,msg:'fixture'"` + "\n",
	} {
		w, err := z.Create("crs-fixture/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rules", digest+".zip"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestOfflineRuleVersionAndExactException(t *testing.T) {
	dir := t.TempDir()
	digest := fixtureBundle(t, dir)
	if versions := bundles(dir); len(versions) != 1 || versions[0] != digest {
		t.Fatal(versions)
	}
	c := policy()
	p := c.Profiles["live"]
	p.Bundle = digest
	c.Profiles["live"] = p
	c.Sites["b.example.org"] = "live"
	c.Exceptions = []Exception{{"a.example.org", "/editor", "GET", 941100, "title"}}
	engine, err := Compile(dir, c)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for _, v := range []struct {
		site, path, method, arg string
		code                    int
	}{
		{"a.example.org", "/editor", "GET", "title", 0},
		{"a.example.org", "/editor", "GET", "other", 403},
		{"a.example.org", "/editor/child", "GET", "title", 403},
		{"b.example.org", "/editor", "GET", "title", 403},
		{"a.example.org", "/editor", "POST", "title", 403},
	} {
		q := sample()
		q.Site = v.site
		q.Headers.Set("Host", v.site)
		q.Method = v.method
		q.Path = v.path
		q.URI = q.Path + "?" + v.arg + "=example-title"
		d := engine.Evaluate(q, time.Now())
		if d.Code != v.code || v.code > 0 && (d.Event.Param != v.arg || d.Event.Rule != 941100) {
			t.Fatalf("%+v: %+v", v, d.Event)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "rules", digest+".zip"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Compile(dir, c); !errors.Is(err, ErrBundle) {
		t.Fatal("modified offline rules accepted", err)
	}
}

func TestAccessOrderChallengeRateAndPreview(t *testing.T) {
	c := policy()
	c.Groups["local"] = []string{"192.0.2.0/24"}
	c.Rules = []Rule{
		{Name: "later", Priority: 20, Prefix: "/private", Action: "deny"},
		{Name: "first", Priority: 10, Prefix: "/private", IPGroup: "local", Agent: "Mozilla", Hours: []int{21, 6}, Action: "ban"},
		{Name: "interactive", Priority: 30, Prefix: "/verify", Action: "challenge"},
	}
	rate := c.Profiles["live"]
	rate.Rate = 1
	rate.Burst = 0
	c.Profiles["limited"] = rate
	c.Routes = []Route{{"a.example.org", "/fast", "", "limited"}}
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	now := time.Date(2026, 1, 1, 22, 0, 0, 0, time.UTC)
	q := sample()
	q.Path = "/private"
	q.URI = q.Path
	if d := e.Evaluate(q, now); d.Code != 403 || d.Event.Custom != "first" || d.Event.BanUntil.IsZero() {
		t.Fatal(d)
	}
	q.Path = "/verify"
	q.URI = q.Path
	if d := e.Evaluate(q, now); d.Event.Reason != "temporary_ban" {
		t.Fatal(d)
	}
	q.IP = "192.0.2.2"
	d := e.Evaluate(q, now)
	if d.Code != 429 || d.Proof == "" {
		t.Fatal("expected interactive challenge")
	}
	q.Headers.Set("Cookie", (&http.Cookie{Name: "zjp_verified", Value: d.Proof}).String())
	if d = e.Evaluate(q, now); d.Code != 0 {
		t.Fatal("verified request not released")
	}
	if d = e.Evaluate(q, now.Add(11*time.Minute)); d.Code != 429 {
		t.Fatal("expired proof accepted")
	}
	q = sample()
	q.Path = "/fast"
	q.URI = q.Path
	if e.Evaluate(q, now).Code != 0 || e.Evaluate(q, now).Code != 429 {
		t.Fatal("route limit not isolated from site ban")
	}
	m := &Manager{Store: &Store{dir: t.TempDir()}}
	entry := logmap.Entry{IP: q.IP, Site: q.Site, Time: now, Method: "GET", Path: "/private", UA: "Mozilla", Status: 200}
	result, err := m.Preview(c, []logmap.Entry{entry})
	if err != nil || result != (Preview{1, 1, 1, 1}) {
		t.Fatal(result, err)
	}
}

func TestConcurrentFirstOpenAndValidation(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			s, err := Open(dir)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			if _, cfg, err := s.current(); err != nil || len(cfg.activeProfiles()) != 0 {
				t.Error("not off by default", err)
			}
		})
	}
	wg.Wait()
	c := policy()
	c.Routes = []Route{{"a.example.org", "/a", "GET", "off"}, {"a.example.org", "/a", "GET", "standard"}}
	if c.validate() == nil {
		t.Fatal("duplicate route accepted")
	}
	c = policy()
	c.Rules = []Rule{{Name: "restricted", Country: "invalid", Action: "deny"}}
	if c.validate() == nil {
		t.Fatal("invalid country code accepted")
	}
	c = policy()
	c.Exceptions = []Exception{{"a.example.org", "/editor", "GET", 941100, "two args"}}
	if c.validate() == nil {
		t.Fatal("ambiguous exception accepted")
	}
	if _, _, err := render(policy(), 2, "/run/waf.sock", strings.Repeat("x", 50)); err == nil {
		t.Fatal("relative path accepted")
	}
}

func BenchmarkParallelEvaluate(b *testing.B) {
	e, err := Compile(b.TempDir(), policy())
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		q := sample()
		for pb.Next() {
			if d := e.Evaluate(q, time.Now()); d.Event.Outcome != "allow" {
				b.Error("unexpected hit")
				return
			}
		}
	})
}
