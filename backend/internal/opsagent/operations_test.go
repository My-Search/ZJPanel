package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/sitecheck"
)

func opsTestSession(t *testing.T, s *Service, mode string) *model.OpsAgentSession {
	t.Helper()
	s.box = pkg.NewSecretBox(make([]byte, 32))
	sess, err := s.CreateSession("test", "manual", nil, "user", "test", mode)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}
func changeCall(t *testing.T, s *Service, sess *model.OpsAgentSession, name string, args map[string]any) (model.OpsChange, bool) {
	t.Helper()
	call := testRegisteredCall(t, s, sess.ID, llmCall("check", name, string(mustJSON(args))))
	stop := s.execCall(sess.ID, sess, context.Background(), &sessionRun{}, call)
	var c model.OpsChange
	if err := s.db.Where("message_id = ?", call.RowID).First(&c).Error; err != nil {
		t.Fatal(err)
	}
	return c, stop
}

func TestOpsSecuritySignalsEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"test\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	s := newLongRunTestService(t, srv.URL, nil)
	defer s.Close()
	if err := s.SaveAgentConfig(AgentConfig{DefenseMode: ModeObserve, AttackMode: ModeObserve, EventEnabled: true, Events: map[string]bool{"host.security.ssh_bruteforce": true, "host.security.ssh_breakin": true}}); err != nil {
		t.Fatal(err)
	}
	b := bus.New()
	publisher := agent.New(nil, s.db, nil, s.hub, b)
	b.Subscribe("host.security", func(p map[string]any) { s.handleEvent("host.security", p) })
	send := func(host uint, kind, ip, severity string) {
		publisher.EmitEvent(host, agent.Event{Kind: kind, IP: ip, Severity: severity})
		for deadline := time.Now().Add(5 * time.Second); s.backgroundRunCount() > 0; {
			if time.Now().After(deadline) {
				t.Fatal("event runner timeout")
			}
			time.Sleep(time.Millisecond * 5)
		}
	}
	send(11, "ssh_bruteforce", "192.0.2.1", "warn")
	send(11, "ssh_bruteforce", "192.0.2.1", "warn")
	send(11, "ssh_breakin", "192.0.2.1", "critical")
	send(12, "ssh_bruteforce", "192.0.2.1", "warn")
	send(12, "ssh_breakin", "192.0.2.2", "critical")
	send(12, "ssh_bruteforce", "192.0.2.1", "high")
	var rows []model.OpsAgentSession
	s.db.Order("id").Find(&rows)
	if len(rows) != 5 {
		t.Fatalf("want 5 distinct analyses; got %d", len(rows))
	}
	for i, id := range []uint{11, 11, 12, 12, 12} {
		if rows[i].HostID == nil || *rows[i].HostID != id || rows[i].Status != "idle" {
			t.Fatalf("wrong target for %d: %+v", i, rows[i])
		}
	}
	var incidents []model.OpsIncident
	s.db.Order("id").Find(&incidents)
	if len(incidents) != 3 || incidents[0].Count != 3 || incidents[0].Severity != 4 {
		t.Fatalf("incident correlation: %+v", incidents)
	}
	var signals []model.OpsSignal
	s.db.Order("id").Find(&signals)
	if len(signals) != 5 || signals[0].Count != 2 || signals[0].SessionID == 0 || signals[1].Event != "host.security.ssh_breakin" {
		t.Fatalf("signals: %+v", signals)
	}
}

func TestOpsEventIdentityAndRecurrence(t *testing.T) {
	for _, v := range []any{uint(7), float64(7), json.Number("7"), "7", uint32(7), int64(7)} {
		if resourceID(v) != 7 {
			t.Fatalf("invalid conversion %T", v)
		}
	}
	for _, v := range []any{-1, 2.3, 1e30, "", nil, "7x"} {
		if resourceID(v) != 0 {
			t.Fatalf("bad id accepted: %v", v)
		}
	}
	s := newLongRunTestService(t, "", nil)
	event := func(key string, subscribe bool) model.OpsSignal {
		e := EventDesc{Topic: key, Key: key}
		sig, launch, err := s.recordSignal(e, identifyEvent(e, map[string]any{"domain": "site.test"}), subscribe)
		if err != nil || launch != subscribe {
			t.Fatalf("record %s: %v %t", key, err, launch)
		}
		return sig
	}
	down := event("sitecheck.down", true)
	up := event("sitecheck.up", false)
	next := event("sitecheck.down", true)
	if down.IncidentID != up.IncidentID || next.IncidentID == down.IncidentID {
		t.Fatal("recovery did not split recurring outage")
	}
	if err := s.ReviewIncident(down.IncidentID, "verified fix", 30, false); err != nil {
		t.Fatal(err)
	}
	facts := func() string {
		return s.operationsContext(context.Background(), &model.OpsAgentSession{}, map[string]any{"incidentId": next.IncidentID}).Text
	}
	if !strings.Contains(facts(), "verified fix") {
		t.Fatal(facts())
	}
	s.db.Model(&model.OpsIncident{}).Where("id = ?", down.IncidentID).Update("review_until", time.Now().Add(-time.Hour))
	if strings.Contains(facts(), "verified fix") {
		t.Fatal("expired review reused")
	}
}

func TestOpsAutoIsIndependentOfExternalMCP(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	mustHost(t, s, 7, "test")
	count := 0
	s.startProcess = func(h model.SshHost, cmd string) (commandProcess, error) {
		count++
		return newFakeCommandProcess(time.Millisecond, "", 0), nil
	}
	if err := s.reg.Register(&mcp.Tool{Name: "test_change", Actions: map[string]mcp.ActionSpec{"apply": {Destructive: true}}, Handler: func(map[string]any) (string, error) { count++; return `{"ok":true}`, nil }}); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"manual", "inspect", "event:sitecheck.down"} {
		sess := opsTestSession(t, s, ModeAuto)
		sess.Source = source
		c, stop := changeCall(t, s, sess, "host_exec", map[string]any{"hostId": 7, "command": "test"})
		if stop || c.Status != "unverified" || c.Evidence != "completed · exit=0" {
			t.Fatalf("shell verdict: %+v", c)
		}
		c, stop = changeCall(t, s, sess, "test_change", map[string]any{"action": "apply"})
		if stop || c.Status != "unverified" || c.Risk != "high" || c.Approval != "auto" {
			t.Fatalf("auto: %+v", c)
		}
	}
	if count != 6 || s.AgentConfig().AllowDestructive || s.AgentConfig().AllowSSHExec {
		t.Fatal("internal authorization leaked")
	}
	obs := opsTestSession(t, s, ModeObserve)
	if out := s.dispatch(context.Background(), obs, llmCall("a", "test_change", `{"action":"apply"}`)); out != observeBlocked || count != 6 {
		t.Fatal("observe executed")
	}
}

func TestOpsFileRecoveryAndDrift(t *testing.T) {
	for _, mode := range []string{"restore", "drift", "append", "edit", "new"} {
		t.Run(mode, func(t *testing.T) {
			s := newLongRunTestService(t, "", nil)
			sess := opsTestSession(t, s, ModeAuto)
			path := filepath.Join(t.TempDir(), "app.conf")
			old := "original\r\ncontent\r\n"
			if mode != "new" {
				if err := os.WriteFile(path, []byte(old), 0600); err != nil {
					t.Fatal(err)
				}
			}
			name := "write_file"
			handler := s.ToolWriteFile
			args := map[string]any{"path": path, "content": "updated", "append": mode == "append"}
			if mode == "edit" {
				name = "edit_file"
				handler = s.ToolEditFile
				args = map[string]any{"path": path, "old_string": "original\ncontent", "new_string": "edited"}
			}
			if err := s.reg.Register(&mcp.Tool{Name: name, Mutating: true, RichHandler: handler}); err != nil {
				t.Fatal(err)
			}
			c, stop := changeCall(t, s, sess, name, args)
			if stop || c.Status != "verified" || c.After == "" {
				t.Fatalf("no readback: status=%s proof=%s", c.Status, c.Evidence)
			}
			if mode == "new" {
				if c.Recovery != "none" || s.RestoreChange(context.Background(), c.ID) == nil {
					t.Fatal("new files must not be deleted")
				}
				return
			}
			if c.Snapshot == "" || strings.Contains(c.Snapshot, "original") || strings.Contains(string(mustJSON(c)), c.Snapshot) {
				t.Fatal("snapshot not protected")
			}
			if err := s.DeleteSession(sess.ID); err != nil {
				t.Fatal(err)
			}
			if mode == "drift" {
				if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := s.RestoreChange(context.Background(), c.ID)
			got, _ := os.ReadFile(path)
			if mode == "drift" {
				if err == nil || string(got) != "other" {
					t.Fatal("clobbered later changes")
				}
			} else if err != nil || string(got) != old {
				t.Fatalf("restore: %v %q", err, got)
			}
			if s.RestoreChange(context.Background(), c.ID) == nil {
				t.Fatal("replayed restore")
			}
		})
	}
}

type scenarioSite struct {
	revision site.ConfRevision
	samples  []int
	writes   int
	drift    bool
}

func (f *scenarioSite) ConfRevision(uint) (site.ConfRevision, error) { return f.revision, nil }
func (f *scenarioSite) PrepareConf(v string) string                  { return v }
func (f *scenarioSite) ReplaceConf(_ uint, version, content string, advanced bool) (site.ConfRevision, error) {
	if version != f.revision.Version {
		return site.ConfRevision{}, site.ErrConfChanged
	}
	f.writes++
	f.revision.Content = content
	f.revision.Advanced = advanced
	f.revision.Version = fmt.Sprint(f.writes)
	return f.revision, nil
}
func (f *scenarioSite) ConfigFor(model.Site) sitecheck.ConfigView {
	return sitecheck.ConfigView{Config: model.SiteCheckConfig{Enabled: true}}
}
func (f *scenarioSite) Test(model.Site, model.SiteCheckConfig) sitecheck.Result {
	code := f.samples[0]
	f.samples = f.samples[1:]
	if f.drift && len(f.samples) == 0 {
		f.revision.Version = "changed"
		f.revision.Content = "other"
	}
	if code == 200 {
		return sitecheck.Result{Status: sitecheck.StatusOnline, Code: code}
	}
	if code == 0 {
		return sitecheck.Result{Status: sitecheck.StatusError, ErrorType: sitecheck.ErrorTypeTimeout}
	}
	return sitecheck.Result{Status: sitecheck.StatusOffline, Code: code, ErrorType: sitecheck.ErrorTypeStatusCode}
}
func TestOpsSiteRecoveryScenarios(t *testing.T) {
	for _, tc := range []struct {
		name    string
		samples []int
		drift   bool
		want    string
		writes  int
	}{
		{"healthy", []int{200, 200}, false, "verified", 1},
		{"502 regression", []int{200, 502, 502, 200}, false, "rolled_back", 2},
		{"already down", []int{502, 502}, false, "failed", 1},
		{"timed out", []int{200, 0}, false, "unverified", 1},
		{"transient", []int{200, 503, 200}, false, "verified", 1},
		{"operator edit", []int{200, 502, 502}, true, "conflict", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newLongRunTestService(t, "", nil)
			sess := opsTestSession(t, s, ModeAuto)
			if err := s.db.Create(&model.Site{ID: 1, Domain: "site.test"}).Error; err != nil {
				t.Fatal(err)
			}
			f := &scenarioSite{revision: site.ConfRevision{Content: "before", Version: "0", Enabled: true, Restorable: true}, samples: tc.samples, drift: tc.drift}
			s.SetSiteServices(f, f)
			if err := s.reg.Register(&mcp.Tool{Name: "site_admin", Actions: map[string]mcp.ActionSpec{"conf_save": {Mutating: true}}, Handler: func(map[string]any) (string, error) { t.Error("unguarded dispatch"); return "", nil }}); err != nil {
				t.Fatal(err)
			}
			c, _ := changeCall(t, s, sess, "site_admin", map[string]any{"siteId": 1, "action": "conf_save", "conf": "after"})
			if c.Status != tc.want || f.writes != tc.writes || len(f.samples) != 0 {
				t.Fatalf("got %s writes=%d evidence=%s", c.Status, f.writes, c.Evidence)
			}
			if tc.writes == 2 && (f.revision.Advanced || f.revision.Content != "before") {
				t.Fatal("incomplete rollback")
			}
			if tc.drift && f.revision.Content != "other" {
				t.Fatal("lost operator edits")
			}
		})
	}
}

func TestOpsStopAndEvidence(t *testing.T) {
	g := guardFor(&model.OpsAgentSession{Source: "inspect"})
	if g.steps == 0 || g.tokens == 0 || g.duration == 0 {
		t.Fatal("missing inspection budget")
	}
	if guardFor(&model.OpsAgentSession{Source: "manual"}).steps != 0 {
		t.Fatal("interactive budget changed")
	}
	c := registeredCall{ToolCall: llmCall("1", "test", `{"x":1,"y":2}`)}
	if !g.allow(c, true) || !g.allow(c, true) {
		t.Fatal("first retry missing")
	}
	c.Arguments = `{"y":2, "x":1}`
	if g.allow(c, true) {
		t.Fatal("repeated mutation")
	}
	if runVerdict([]model.OpsChange{{Status: "verified"}, {Status: "unverified"}}) != "unverified" {
		t.Fatal("misleading verdict")
	}
	if runVerdict([]model.OpsChange{{Status: "verified"}, {Status: "executing"}}) != "unknown" {
		t.Fatal("pending treated as passed")
	}
}

func TestOpsFactsAndExpiry(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := opsTestSession(t, s, ModeObserve)
	project := model.ComposeProject{Name: "demo", Dir: "/app", Services: `[{"name":"web","ports":["8080:80"],"env":"hidden-data"}]`}
	if err := s.db.Create(&project).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&model.Site{Domain: "demo.test", ComposeProjectID: &project.ID}).Error; err != nil {
		t.Fatal(err)
	}
	out := s.operationsContext(context.Background(), sess, map[string]any{"domain": "demo.test"})
	if !strings.Contains(out.Text, "8080:80") || strings.Contains(out.Text, "hidden-data") {
		t.Fatal(out.Text)
	}
	s.toolMemorySave(sess, map[string]any{"key": "sample", "kind": "success", "content": "test-fact", "ttlDays": 1})
	if len(s.relatedMemories(sess)) != 1 {
		t.Fatal("missing memory")
	}
	s.db.Model(&model.OpsAgentMemory{}).Where("key = ?", "sample").Update("expires_at", time.Now().Add(-time.Minute))
	if len(s.relatedMemories(sess)) != 0 || strings.Contains(s.toolMemorySearch(nil), "test-fact") {
		t.Fatal("expired memory used")
	}
}
