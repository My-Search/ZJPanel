package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/ws"
)

func defenseService(t *testing.T) (*Service, model.SshHost) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.SshHost{}, &model.Setting{}, &model.Site{}, &model.HostCheck{}, &model.DefenseCheck{}, &model.DefenseEvent{}, &model.DefenseRevision{}, &model.DefenseAction{}, &model.WafHit{}); err != nil {
		t.Fatal(err)
	}
	h := model.SshHost{Group: "demo", OS: "linux", AgentID: "agent-a", AgentCaps: "defense,defense_v2,audit"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	return New(nil, db, nil, ws.NewHub(), bus.New()), h
}

func TestDefenseHierarchyConflictAndRollback(t *testing.T) {
	s, h := defenseService(t)
	global := DefaultDefensePolicy()
	global.SSH.MaxFails = 8
	if _, err := s.SaveDefensePolicy(global); err != nil {
		t.Fatal(err)
	}
	get := func(scope string) PolicyView {
		v, err := s.DefensePolicy(h.ID, scope, true)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	group := get("group")
	if !group.Inherit || group.Template.SSH.MaxFails != 8 {
		t.Fatalf("bad initial inheritance: %+v", group)
	}
	group.Template.SSH.MaxFails = 6
	change := PolicyChange{Scope: "group", ScopeKey: group.Scope, Version: &group.Version, Policy: group.Template}
	if _, err := s.ChangeDefensePolicy(h.ID, change); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeDefensePolicy(h.ID, change); !errors.Is(err, ErrPolicyConflict) {
		t.Fatalf("expected conflict: %v", err)
	}
	v := get("host")
	if v.Source != "group:demo" || v.Effective.SSH.MaxFails != 6 || v.Hash != v.Effective.Hash() {
		t.Fatal("incorrect group resolution")
	}
	p := v.Template
	p.SSH.MaxFails = 3
	p.SiteRoots = []string{"/not-a-template-root"}
	if _, err := s.ChangeDefensePolicy(h.ID, PolicyChange{Scope: "host", Version: &v.Version, Policy: p}); err != nil {
		t.Fatal(err)
	}
	v = get("host")
	restore := v.Version
	if v.Source != "host:1" || len(v.Effective.SiteRoots) != 0 || v.Effective.SSH.MaxFails != 3 {
		t.Fatal("bad host override")
	}
	if _, err := s.ChangeDefensePolicy(h.ID, PolicyChange{Scope: "host", Version: &v.Version, Inherit: true}); err != nil {
		t.Fatal(err)
	}
	v = get("host")
	if !v.Inherit || v.Source != "group:demo" {
		t.Fatal("inheritance not restored")
	}
	if _, err := s.ChangeDefensePolicy(h.ID, PolicyChange{Scope: "host", Version: &v.Version, Restore: restore}); err != nil {
		t.Fatal(err)
	}
	v = get("host")
	if v.Inherit || v.Version == restore || v.Effective.SSH.MaxFails != 3 || len(v.History) != 3 {
		t.Fatal("rollback should be a new revision")
	}
	if err := s.db.Model(&h).Update("group", "new").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeDefensePolicy(h.ID, change); !errors.Is(err, ErrPolicyConflict) {
		t.Fatal("old group draft followed a moved host")
	}
}

func TestDefenseBatchRecoveryAndDisabledGate(t *testing.T) {
	s, h := defenseService(t)
	notified := 0
	s.SetDefenseHooks(nil, func(uint, string) { notified++ })
	events := []Event{{UID: randomHex(16), Kind: "ssh_breakin", Severity: "critical", IP: "2001:db8::4", Time: time.Now().UTC()}}
	send := func() {
		t.Helper()
		if err := s.acceptDefenseBatch(h.ID, map[string]any{"batch": randomHex(16), "events": events}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	send()
	if notified != 1 || len(s.events[h.ID]) != 1 {
		t.Fatal("duplicate delivery after lost acknowledgement")
	}
	p := DefaultDefensePolicy()
	p.Enabled = false
	if _, err := s.SaveDefensePolicy(p); err != nil {
		t.Fatal(err)
	}
	events[0].UID = randomHex(16)
	send()
	s.onEvent(h.ID, map[string]any{"event": Event{Kind: "ssh_bruteforce", Severity: "critical", IP: "2001:db8::4"}})
	if notified != 1 || len(s.events[h.ID]) != 1 {
		t.Fatal("disabled detector still triggered a live event")
	}
	// 使用全新服务实例，不能依赖上一实例的事件环。
	restart := New(nil, s.db, nil, ws.NewHub(), bus.New())
	page, err := restart.DefenseEvents(h.ID, DefenseFilter{Limit: 20, Category: "login", Q: "2001:db8"})
	if err != nil || page.Total != 3 {
		t.Fatalf("persistent login history: %d %v", page.Total, err)
	}
	pending, err := restart.DefenseEvents(h.ID, DefenseFilter{State: "pending", Limit: 10})
	if err != nil || pending.Total != 1 {
		t.Fatalf("disabled backlog must not become pending: %+v %v", pending, err)
	}
	id := pending.Items[0].ID
	if err := restart.ReviewDefense(h.ID+1, id, "resolved", ""); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("cross-host review accepted")
	}
	if err := restart.ReviewDefense(h.ID, id, "investigating", "checked"); err != nil {
		t.Fatal(err)
	}
	if err := restart.storeDefenseEvents(h.ID, []Event{{Kind: "file_changed", Severity: "warn", Path: "/example", Time: events[0].Time.Add(time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	d, err := restart.DefenseDetail(h.ID, id)
	if err != nil || len(d.History) != 1 || d.History[0].Note != "checked" || d.Event.State != "investigating" || !d.Chain {
		t.Fatalf("incorrect review or correlation: %+v %v", d, err)
	}
}

func TestDefenseAtomicBaselineAndBinding(t *testing.T) {
	s, h := defenseService(t)
	payload := agentproto.AuditResult{State: "partial", Findings: []agentproto.Finding{{ID: "account.keys", Risk: "critical", Source: "/example", Value: "0666"}}}
	if err := s.db.Exec(`CREATE TRIGGER reject_event BEFORE INSERT ON defense_events BEGIN SELECT RAISE(ABORT, 'test'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.saveCheck(h, "accounts", payload, nil); err == nil {
		t.Fatal("expected event persistence failure")
	}
	if len(s.LatestChecks(h.ID)) != 0 || len(s.events[h.ID]) != 0 {
		t.Fatal("failed transaction advanced baseline")
	}
	if err := s.db.Exec("DROP TRIGGER reject_event").Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.saveCheck(h, "accounts", payload, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.events[h.ID]) != 1 {
		t.Fatal("unchanged baseline event duplicated")
	}
	var count int64
	if err := s.db.Model(&model.DefenseCheck{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("history: %d %v", count, err)
	}
	h.AgentID = "other"
	if err := s.saveCheck(h, "accounts", payload, nil); err == nil {
		t.Fatal("stale binding accepted")
	}
}

func TestDefenseFailedCheckDoesNotResetBaseline(t *testing.T) {
	s, host := defenseService(t)
	finding := agentproto.Finding{ID: "network.listener", Risk: "critical", Source: "[::]:6379/tcp", Access: "allowed"}
	check := agentproto.AuditResult{State: "complete", Findings: []agentproto.Finding{finding}}
	save := func(r agentproto.AuditResult, failure error) {
		t.Helper()
		if err := s.saveCheck(host, "exposure", r, failure); err != nil {
			t.Fatal(err)
		}
	}
	save(check, nil)
	for range 2 {
		save(agentproto.AuditResult{}, errors.New("timeout"))
	}
	if latest := s.LatestChecks(host.ID)["exposure"]; latest.OK || latest.Result != nil || latest.Error != "timeout" {
		t.Fatal("a failed check must not expose the previous result as current")
	}
	save(check, nil)
	if got := len(s.events[host.ID]); got != 1 {
		t.Fatalf("unchanged finding alerted again after a timeout: %d events", got)
	}
	check.Findings[0].Source = "[::]:3306/tcp"
	save(check, nil)
	if got := len(s.events[host.ID]); got != 2 {
		t.Fatalf("newly exposed port did not produce a separate event: %d events", got)
	}
}

func TestDefenseHealthRequiresEvidence(t *testing.T) {
	s, h := defenseService(t)
	s.conns[h.ID] = &conn{}
	report := agentproto.DefenseHealth{Enabled: true, Persisted: true, Hash: "a", LogStatus: "ready", Source: "journald", BanStatus: "disabled", Files: agentproto.MonitorStatus{State: "ready", Checked: 4}, Processes: agentproto.MonitorStatus{State: "disabled"}}
	for _, tc := range []struct{ state, want string }{{"starting", "starting"}, {"ready", "ready"}, {"stale", "degraded"}, {"error", "degraded"}} {
		report.Files.State = tc.state
		s.receiveDefenseHealth(h.ID, report)
		if got := s.DefenseReport(h.ID); got.Status != tc.want {
			t.Fatalf("%s: got %s", tc.state, got.Status)
		}
	}
	if len(s.events[h.ID]) != 1 {
		t.Fatal("degraded transition should be recorded once")
	}
	s.defenseReports.Store(h.ID, DefenseReport{ReceivedAt: time.Now().Add(-time.Minute), Status: "ready"})
	if s.DefenseReport(h.ID).Status != "stale" {
		t.Fatal("old heartbeat trusted")
	}
}

// 本地 WebSocket 往返覆盖 Exec 参数、回执、快照序号及处置审计，不运行系统指令。
func TestDefenseCommandLifecycle(t *testing.T) {
	s, h := defenseService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	requests := make(chan map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer socket.CloseNow()
		pushes := 0
		for {
			var cmd struct {
				ID, Kind string
				Params   map[string]any
			}
			if wsjson.Read(ctx, socket, &cmd) != nil {
				return
			}
			var out string
			switch cmd.Kind {
			case "defense_policy":
				pushes++
				b, _ := json.Marshal(map[string]any{"hash": cmd.Params["hash"], "revision": cmd.Params["revision"], "persisted": pushes > 1})
				out = string(b)
			case "accounts_audit":
				out = `{"state":"complete","findings":[{"id":"account.keys","key":"k","risk":"critical","value":"0666","source":"/demo/.ssh/authorized_keys","fix":"permissions"}]}`
			case "defense_action":
				requests <- cmd.Params
				out = randomHex(16)
			}
			s.onResult(h.ID, map[string]any{"id": cmd.ID, "kind": cmd.Kind, "ok": true, "output": out})
		}
	}))
	defer srv.Close()
	socket, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.CloseNow()
	s.conns[h.ID] = &conn{c: socket}
	if s.PushDefensePolicy(h.ID) != 0 || s.PushDefensePolicy(h.ID) != 1 {
		t.Fatal("disk acknowledgement was not checked")
	}
	if _, err = s.Audit(h.ID, "accounts"); err != nil {
		t.Fatal(err)
	}
	check := s.LatestChecks(h.ID)["accounts"]
	req := Remediation{Kind: "accounts", Action: "permissions", CheckedAt: check.CheckedAt}
	if _, err = s.DefenseAction(h.ID, req); err == nil {
		t.Fatal("confirmation missing")
	}
	req.Confirm = true
	req.CheckedAt = req.CheckedAt.Add(-time.Second)
	if _, err = s.DefenseAction(h.ID, req); err == nil {
		t.Fatal("stale check accepted")
	}
	req.CheckedAt = check.CheckedAt
	if _, err = s.DefenseAction(h.ID, req); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatal("unexpected action count")
	}
	if p := <-requests; p["source"] != "/demo/.ssh/authorized_keys" || p["value"] != "0666" || p["confirm"] != true {
		t.Fatal("did not bind the original evidence")
	}
	page, err := s.DefenseEvents(h.ID, DefenseFilter{Category: "action", Limit: 5})
	if err != nil || page.Total != 1 {
		t.Fatal("missing remediation audit")
	}
}
