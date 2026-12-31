package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gnet "github.com/shirou/gopsutil/v4/net"
	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/portforward"
	"zjpanel/backend/internal/procstat"
)

func TestDefenseAuthResumesAtEOFAndRotation(t *testing.T) {
	name := filepath.Join(t.TempDir(), "auth.log")
	write := func(flags int, data string) {
		t.Helper()
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|flags, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(data); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	write(os.O_TRUNC, "history\n")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	out := make(chan string, 8)
	done := make(chan error, 1)
	monitorMu.Lock()
	previous := monitor
	monitor = agentproto.DefenseHealth{}
	monitorMu.Unlock()
	go func() { done <- followAuth(ctx, name, 10*time.Millisecond, out) }()
	defer func() { cancel(); <-done; monitorMu.Lock(); monitor = previous; monitorMu.Unlock() }()
	for {
		monitorMu.Lock()
		ready := monitor.Source == name && monitor.LogStatus == "ready"
		monitorMu.Unlock()
		if ready {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("log never ready")
		}
		time.Sleep(time.Millisecond)
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-out:
			if got != want {
				t.Fatalf("read %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("missing %s", want)
		}
	}
	write(os.O_APPEND, "part")
	select {
	case <-out:
		t.Fatal("partial line emitted")
	case <-time.After(40 * time.Millisecond):
	}
	write(os.O_APPEND, " two\n")
	expect("part two")
	write(os.O_APPEND, "later\n")
	expect("later")
	write(os.O_TRUNC, "new\n")
	expect("new")
	write(os.O_TRUNC, "regrown after truncate\n")
	expect("regrown after truncate")
}

func TestDefenseAuthFileReplacement(t *testing.T) {
	// 已打开句柄仍指向旧 inode，原路径已有新文件。无需依赖 Windows 不支持的打开中重命名。
	name := filepath.Join(t.TempDir(), "auth.log")
	if err := os.WriteFile(name, []byte("after rotate\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := os.Create(name + ".1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	out := make(chan string, 1)
	done := make(chan error, 1)
	monitorMu.Lock()
	previous := monitor
	monitorMu.Unlock()
	go func() { done <- followAuthFile(ctx, name, old, 10*time.Millisecond, out) }()
	defer func() { cancel(); <-done; monitorMu.Lock(); monitor = previous; monitorMu.Unlock() }()
	select {
	case line := <-out:
		if line != "after rotate" {
			t.Fatalf("unexpected line: %s", line)
		}
	case <-ctx.Done():
		t.Fatal("failed to switch to replacement log")
	}
}

func TestDefenseDisabledAndIPv6Ladder(t *testing.T) {
	p := defaultDefensePolicy()
	p.Enabled = false
	p.LoginAudit = true
	p.SSH.MaxFails = 3
	p.SSH.Ladder = []int{7200, 86400}
	freshPolicy(t, p)
	tr := newAttackTracker()
	var bans []int
	var events []map[string]any
	tr.ban = func(m map[string]any) (bool, string) { bans = append(bans, m["seconds"].(int)); return true, "" }
	emit := func(e map[string]any) { events = append(events, e) }
	line := "Failed password for demo from 2001:db8::9 port 4321 ssh2"
	for range 6 {
		tr.sshLine(line, emit)
	}
	if len(events) != 0 || len(bans) != 0 || len(tr.fails) != 0 {
		t.Fatal("disabled policy produced events or state")
	}
	p.Enabled = true
	if err := applyPolicy(p, ""); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		tr.sshLine(line, emit)
	}
	if len(bans) != 2 || bans[0] != 3600 || bans[1] != 7200 {
		t.Fatalf("ladder: %v", bans)
	}
	tr.sshLine("Accepted password for demo from 2001:0db8::9 port 4321 ssh2", emit)
	if last := events[len(events)-1]; last["kind"] != "ssh_breakin" || last["ip"] != "2001:db8::9" {
		t.Fatalf("missing IPv6 correlation: %+v", last)
	}
	p.Exceptions = []agentproto.Exception{{IP: "2001:db8::/64", Until: time.Now().Add(time.Minute)}}
	if !ipProtected("2001:db8::9", p) {
		t.Fatal("IPv6 exception ignored")
	}
	p.Exceptions[0].Until = time.Now().Add(-time.Minute)
	if ipProtected("2001:db8::9", p) {
		t.Fatal("expired exception still in effect")
	}
}

func TestDefenseFailedPolicyPreservesPrevious(t *testing.T) {
	p := defaultDefensePolicy()
	p.Revision = 6
	freshPolicy(t, p)
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := applyPolicy(p, p.Hash()); err != nil {
		t.Fatal(err)
	}
	q := p
	q.Revision++
	if err := applyPolicy(q, p.Hash()); err == nil {
		t.Fatal("accepted mismatched policy digest")
	}
	disk, err := readPolicy()
	if err != nil || disk.Revision != p.Revision {
		t.Fatal("old policy damaged")
	}
	defensePath = filepath.Join(t.TempDir(), "absent", "defense.json")
	if err := applyPolicy(q, q.Hash()); err == nil || currentPolicy().Revision != 6 {
		t.Fatal("failed write changed active revision")
	}
	old := spoolPath
	spoolPath = filepath.Join(t.TempDir(), "queue")
	defer func() { spoolPath = old }()
	if h := (&client{}).defenseHealth(); h.Persisted || h.Error != "write" {
		t.Fatal("failed policy reported as persisted")
	}
}

func TestDefenseWebCoverageAndIncrementalScan(t *testing.T) {
	root := t.TempDir()
	p := defensePolicy{WebRoots: []string{root}}
	scan := func(prev scriptCache) (agentproto.ScanCoverage, string, scriptCache) {
		c, f, next := scanWeb(t.Context(), p, prev, func(agentproto.ScanCoverage) {})
		r := agentproto.AuditResult{Coverage: &c, Findings: f}
		r.Assess()
		return c, r.State, next
	}
	if c, state, _ := scan(scriptCache{}); state != "unknown" || c.Checked != 0 {
		t.Fatal("empty directory treated as safe")
	}
	file := filepath.Join(root, "index.php")
	if err := os.WriteFile(file, []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	c, state, cache := scan(scriptCache{})
	if c.Checked != 1 || state != "complete" {
		t.Fatal("expected one analyzed script")
	}
	if c, _, _ := scan(cache); c.Cached != 1 {
		t.Fatal("unchanged script not reused")
	}
	if err := os.WriteFile(file, []byte("edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := scan(cache); c.Cached != 0 {
		t.Fatal("same-size change skipped")
	}
	p.WebRoots = append(p.WebRoots, filepath.Join(root, "missing"))
	if c, state, _ := scan(cache); state != "partial" || c.Unreadable != 1 {
		t.Fatal("missing explicit root ignored")
	}
}

func TestDefenseFileEvidenceAndPartialCoverage(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "account")
	if err := os.WriteFile(name, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	prev, st, dirs := collectFileMarks(t.Context(), []string{name}, nil, nil, fileBaseline{}, true)
	if st.Checked != 1 || len(dirs) != 1 || dirs[0] != dir {
		t.Fatalf("file parent not watched: %v", dirs)
	}
	if err := os.WriteFile(name, []byte("private-example"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "absent")
	next, st, _ := collectFileMarks(t.Context(), []string{name, missing}, nil, []string{missing}, prev, true)
	if st.State != "partial" || st.Failed != 1 {
		t.Fatal("missing configured file should degrade coverage")
	}
	var events []map[string]any
	compareMarks(prev, next, func(m map[string]any) { events = append(events, m) })
	raw, _ := json.Marshal(events)
	if len(events) != 1 || events[0]["kind"] != "file_changed" || strings.Contains(string(raw), "private-example") {
		t.Fatal("incorrect file evidence")
	}
}

func TestDefenseProcessEscalationAndPIDReuse(t *testing.T) {
	var base processBaseline
	rows := []procstat.Info{{PID: 99, User: "demo", StartedAt: 10, CPU: 93, Name: "worker"}}
	conn := []gnet.ConnectionStat{{Pid: 99, Status: "ESTABLISHED", Laddr: gnet.Addr{Port: 34567}, Raddr: gnet.Addr{IP: "2001:db8::3"}}}
	var events []string
	observe := func() {
		base.observe(rows, conn, func(int32) string { return filepath.Join(string(filepath.Separator), "tmp", "worker") }, func(m map[string]any) { events = append(events, m["severity"].(string)) })
	}
	for range 5 {
		observe()
	}
	if strings.Join(events, ",") != "warn,critical" {
		t.Fatalf("expected one alert and one escalation, got %v", events)
	}
	rows[0].StartedAt++
	rows[0].User = "root"
	conn = nil
	observe()
	if len(events) != 2 {
		t.Fatal("PID reuse mistaken for privilege change")
	}
}

func TestDefenseSpoolRecovery(t *testing.T) {
	old := spoolPath
	spoolPath = filepath.Join(t.TempDir(), "events.jsonl")
	t.Cleanup(func() { spoolPath = old })
	// 缺 UID 或 UID 长度不合法的损坏记录会让面板拒绝整个批次，载入时丢弃并计入丢失。
	seed := `{"kind":"ssh_failed"}
{"kind":"ssh_breakin","uid":"partial"}
{"kind":"file_changed","uid":"` + eventID() + `"}`
	if err := os.WriteFile(spoolPath, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	first := &client{}
	if n, lost := first.outbox.stats(); n != 1 || lost != 2 {
		t.Fatalf("expected one valid event and two dropped, got %d/%d", n, lost)
	}
	// 模拟迁移完成后进程在最后一个换行符写入前退出。
	if err := os.Truncate(spoolPath, int64(first.outbox.size-1)); err != nil {
		t.Fatal(err)
	}
	restart := &client{}
	restart.emitEvent(map[string]any{"kind": "ssh_login", "severity": "info"})
	reloaded := &client{}
	if n, _ := reloaded.outbox.stats(); n != 2 {
		t.Fatalf("append corrupted the last record: %d events", n)
	}
	for i, row := range reloaded.outbox.rows {
		var e agentproto.Event
		if json.Unmarshal(row, &e) != nil || len(e.UID) != 32 {
			t.Fatalf("invalid event ID at %d blocks delivery", i)
		}
		if i < 1 && string(row) != string(first.outbox.rows[i]) {
			t.Fatalf("event ID changed on restart at %d", i)
		}
	}
}

func TestDefenseSpoolByteLimit(t *testing.T) {
	old := spoolPath
	spoolPath = filepath.Join(t.TempDir(), "events.jsonl")
	t.Cleanup(func() { spoolPath = old })
	// 每条恰好 4 KiB，占满队列后，新告警需要淘汰两条普通记录。
	var buf strings.Builder
	for range spoolMax {
		line := `{"kind":"ssh_failed","severity":"info","uid":"` + eventID() + `","detail":"`
		buf.WriteString(line + strings.Repeat("x", spoolBytes/spoolMax-len(line)-3) + "\"}\n")
	}
	if err := os.WriteFile(spoolPath, []byte(buf.String()), 0600); err != nil {
		t.Fatal(err)
	}
	c := &client{}
	c.outbox.open(true)
	c.flushSpool()
	inflight := c.outbox.n
	c.emitEvent(map[string]any{"kind": "ssh_breakin", "severity": "critical", "detail": strings.Repeat("x", 5000)})
	if n, lost := c.outbox.stats(); n != spoolMax-1 || lost != 2 || c.outbox.size > spoolBytes {
		t.Fatalf("unexpected queue size=%d bytes=%d lost=%d", n, c.outbox.size, lost)
	}
	c.ackEvents(c.outbox.batch)
	restart := &client{}
	n, _ := restart.outbox.stats()
	if n != spoolMax-1-inflight || !strings.Contains(string(restart.outbox.rows[n-1]), "ssh_breakin") {
		t.Fatal("critical alert was lost despite available low-priority records")
	}
}

func TestDefenseForwardExposure(t *testing.T) {
	var s accessSnapshot
	if err := json.Unmarshal([]byte(`{"managed":{"status":"active","protectedKnown":true,"protocolScoped":true},"effective":{"enabled":true}}`), &s); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		family, addr, source, want string
	}{
		{"ipv4", "0.0.0.0", "0.0.0.0/0", "forward"},
		{"ipv6", "::", "::/0", "forward"},
		{"ipv4", "0.0.0.0", "192.0.2.0/24", "forwardRestricted"},
		{"ipv6", "::", "2001:db8::/64", "forwardRestricted"},
		{"ipv4", "::", "0.0.0.0/0", "restricted"},
	} {
		rule := portforward.AllowRule{NfProto: tc.family, Proto: "tcp", Port: 6379, Sources: []string{tc.source}}
		s.Forward = []string{rule.NftExpr()}
		if got := s.classify(listener{Addr: tc.addr, Proto: "tcp", Port: 6379}); got != tc.want {
			t.Errorf("%s on %s: got %q, want %q", s.Forward[0], tc.addr, got, tc.want)
		}
	}
	s.Forward = nil
	if got := s.classify(listener{Addr: "::", Proto: "tcp", Port: 6379}); got != "unknown" {
		t.Errorf("unreadable forward chain treated as %q", got)
	}
	if got := s.classify(listener{Addr: "::", Proto: "tcp", Port: 6379, Process: "docker:demo"}); got != "restricted" {
		t.Errorf("missing INPUT evidence leaked into DNAT: %q", got)
	}
	s.Effective.Rules = []firewall.Rule{{Proto: "tcp", Enabled: true, PortSpec: "6379", SourceCIDR: "2001:db8::/64"}}
	if got := s.classify(listener{Addr: "::", Proto: "tcp", Port: 6379}); got != "unknown" {
		t.Errorf("source rule cannot prove the missing chain is restricted: %q", got)
	}
	s.Effective.Rules[0].SourceCIDR = ""
	if got := s.classify(listener{Addr: "::", Proto: "tcp", Port: 6379}); got != "allowed" {
		t.Errorf("missing chain hid a confirmed unrestricted rule: %q", got)
	}
}

func TestDefenseAccessClassification(t *testing.T) {
	var s accessSnapshot
	if err := json.Unmarshal([]byte(`{"managed":{"status":"active","protectedKnown":true,"protocolScoped":true},"effective":{"enabled":true,"rules":[{"protocol":"tcp","enabled":true,"portSpec":"3306","sourceCidr":"2001:db8::/64"},{"protocol":"tcp","portSpec":"8080","enabled":true}]}}`), &s); err != nil {
		t.Fatal(err)
	}
	s.Managed.Status = firewall.StatusActive
	s.Forward = []string{} // 回读到空链，和未能读取独立转发链不同。
	for _, tc := range []struct {
		addr, proto string
		port        int
		want        string
	}{{"::1", "tcp", 3306, "local"}, {"10.1.1.2", "tcp", 3306, "private"}, {"::", "tcp", 3306, "sources"}, {"0.0.0.0", "tcp", 3306, "restricted"}, {"::", "udp", 8080, "restricted"}, {"::", "tcp", 8080, "allowed"}} {
		if got := s.classify(listener{Addr: tc.addr, Proto: tc.proto, Port: tc.port}); got != tc.want {
			t.Fatalf("%+v got %s", tc, got)
		}
	}
	s.Forward = []string{"meta nfproto ipv4 tcp dport 6379 accept", "ip6 saddr 2001:db8::/64 tcp dport 8080 accept"}
	if s.classify(listener{Addr: "::", Proto: "tcp", Port: 6379}) != "restricted" {
		t.Fatal("IPv4 forward leaked to IPv6")
	}
	if s.classify(listener{Addr: "0.0.0.0", Proto: "tcp", Port: 6379}) != "forward" {
		t.Fatal("public forward ignored")
	}
	if s.classify(listener{Addr: "0.0.0.0", Proto: "tcp", Port: 6379, Process: "docker:demo"}) != "restricted" {
		t.Fatal("INPUT rule leaked to DNAT")
	}
	if s.classify(listener{Addr: "::", Proto: "tcp", Port: 8080}) != "allowed" {
		t.Fatal("restricted forward hid unrestricted port rule")
	}
	if sourceAccess("0.0.0.0/0", false) != "allowed" {
		t.Fatal("unrestricted CIDR marked restricted")
	}
	s.Drift = true
	if s.classify(listener{Addr: "::", Proto: "tcp", Port: 8080}) != "unknown" {
		t.Fatal("drifted rules trusted")
	}
}
