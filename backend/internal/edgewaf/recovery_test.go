package edgewaf

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/pkg"
)

func TestInterruptedPublishColdStart(t *testing.T) {
	root := t.TempDir()
	cfg := &pkg.Config{DataDir: root, NginxPrefix: root, WAFSocket: "/run/waf.sock", AppDir: "/app"}
	m, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	files := policyFiles(root)
	for _, path := range files.paths() {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
	}
	stage := func(c Config, published bool) uint {
		t.Helper()
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		r := Revision{Data: data, Published: published}
		if err := m.db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	stage(policy(), false)
	if err := files.write("uncommitted", "partial"); err != nil {
		t.Fatal(err)
	}
	if err := m.RecoverPending(); err != nil {
		t.Fatal(err)
	}
	for _, path := range files.paths() {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("unexpected first revision config", err)
		}
	}
	live := stage(policy(), true)
	stage(Defaults(), false)
	if err := files.write("uncommitted", "off"); err != nil {
		t.Fatal(err)
	}
	// 模拟恢复途中写第二个文件失败；不能丢掉恢复标记。
	if err := os.Remove(files.inc); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(files.inc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.RecoverPending(); err == nil {
		t.Fatal("ignored partial restore")
	}
	if err := os.Remove(files.inc); err != nil {
		t.Fatal(err)
	}
	if err := m.RecoverPending(); err != nil {
		t.Fatal(err)
	}
	conf, inc, err := render(policy(), live, cfg.WAFSocket, cfg.AppDir)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{files.conf: conf, files.inc: inc} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != want {
			t.Fatal(name, err)
		}
	}
	var n int64
	if err := m.db.Model(&Revision{}).Count(&n).Error; err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// 正常升级没有中断标记，仍需让已发布的旧配置加载 H2 预读；不覆盖手工更改。
	legacy, ok := strings.CutPrefix(inc, prereadDirective)
	if !ok {
		t.Fatal("active policy missing H2 preread")
	}
	for _, tc := range []struct{ before, after string }{
		{legacy, inc}, {inc, inc}, {legacy + "# custom\n", legacy + "# custom\n"},
	} {
		if err := replaceConfig(files.inc, tc.before); err != nil {
			t.Fatal(err)
		}
		if err := m.RecoverPending(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(files.inc); err != nil || string(got) != tc.after {
			t.Fatal("unexpected upgrade of generated include", err)
		}
	}
	t.Run("preserve managed symlink", func(t *testing.T) {
		// 链接目标即使与旧模板完全相同，也不应替换链接或改写目标。
		target := filepath.Join(root, "managed.inc")
		if err := os.WriteFile(target, []byte(legacy), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(files.inc); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, files.inc); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := m.RecoverPending(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Readlink(files.inc); err != nil {
			t.Fatal("managed link replaced", err)
		}
		if got, err := os.ReadFile(files.inc); err != nil || string(got) != legacy {
			t.Fatal("managed target changed", err)
		}
	})
}

func TestEventWriteRetryAndReceipt(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.db.Exec(`CREATE TRIGGER hold_events BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'fixture'); END`).Error; err != nil {
		t.Fatal(err)
	}
	b := newStream(s)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); b.run(stop) }()
	defer func() { close(stop); <-done }()
	e := Event{ID: "test", Time: time.Now(), Site: "a.example.org", Outcome: "requested", Status: 403}
	b.queue <- e
	b.acks <- receipt{e.ID, e.Status}
	await := func(ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("stream did not reach expected state")
			}
		}
	}
	await(func() bool { return b.writeFailed.Load() && b.pending.Load() == 2 })
	if r, err := s.Report(e.Site, 1); err != nil || r.Checks != 0 {
		t.Fatal("partial commit", r, err)
	}
	if err := s.db.Exec("DROP TRIGGER hold_events").Error; err != nil {
		t.Fatal(err)
	}
	await(func() bool { return !b.writeFailed.Load() && b.pending.Load() == 0 })
	if r, err := s.Report(e.Site, 1); err != nil || r.Checks != 1 || r.Blocked != 1 || b.failures.Load() == 0 {
		t.Fatal(r, err)
	}
}

func TestObserveClientAndRateSignals(t *testing.T) {
	c := policy()
	c.Sites["a.example.org"] = "standard"
	c.Rules = []Rule{{Name: "crawler", Client: "crawler", Action: "ban"}, {Name: "fallback", Action: "deny"}}
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	q := sample()
	q.Headers.Set("User-Agent", "ExampleBot/1.0")
	d := e.Evaluate(q, time.Now())
	if d.Code != 0 || d.Event.Outcome != "observe" || d.Event.Custom != "crawler" || !d.Event.BanUntil.IsZero() {
		t.Fatal(d)
	}
	if !clientMatches("automation", "Go-http-client/1.1") || !clientMatches("empty", "") || clientMatches("crawler", "Mozilla/5.0") {
		t.Fatal("client classification")
	}
	c.Rules[0].Client = "unrecognized"
	if !errors.Is(c.validate(), ErrInvalid) {
		t.Fatal("unknown classification")
	}
	c.Rules = []Rule{{Name: "local", Action: "log", Country: "DE", ASN: 64500}}
	if _, err := Compile(filepath.Join(t.TempDir(), "waf"), c); !errors.Is(err, ErrInvalid) {
		t.Fatal("missing local database", err)
	}
	c.Rules[0].Country = strings.ToLower(c.Rules[0].Country)
	if !errors.Is(c.validate(), ErrInvalid) {
		t.Fatal("invalid country")
	}
}

func TestLimiterResumesAfterIdle(t *testing.T) {
	var l limiter
	p := Profile{Rate: 2, Adaptive: true}
	now := time.Now().Truncate(time.Second)
	for _, offset := range []int{0, 1, 42, 43} {
		l.check("site", "ip", p, now.Add(time.Duration(offset)*time.Second))
	}
	if b := l.traffic["site"]; b.mean != 1 || b.windows != 1 {
		t.Fatal("stale traffic baseline", *b)
	}
	l.check("site", "ip", p, now.Add(41*time.Second))
	if limited, _ := l.check("site", "ip", p, now.Add(43*time.Second)); !limited {
		t.Fatal("out-of-order request replenished tokens")
	}
}
