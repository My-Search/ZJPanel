package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

func newDefenseServer(t *testing.T) *hostSaveServer {
	t.Helper()
	h := newHostSaveServer(t)
	if err := h.db.AutoMigrate(&model.DefenseRevision{}, &model.DefenseEvent{}, &model.DefenseCheck{}, &model.DefenseAction{}, &model.Setting{}, &model.Site{}, &model.WafHit{}); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDefenseHTTPPolicyAndReview(t *testing.T) {
	h := newDefenseServer(t)
	for _, id := range []uint{1, 2} {
		if err := h.db.Create(&model.SshHost{ID: id, OS: "linux", Group: "test"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	const base = "/api/hosts/1/defense"
	unauth := httptest.NewRecorder()
	h.s.r.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, base, nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read: %d", unauth.Code)
	}
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		resp := h.do(t, method, path, body)
		if resp.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, resp.Code, want)
		}
		return resp.Body.Bytes()
	}
	var view agent.PolicyView
	if err := json.Unmarshal(call("GET", base+"/policy?scope=group", nil, 200), &view); err != nil {
		t.Fatal(err)
	}
	if view.Scope != "group:test" || !view.Inherit {
		t.Fatal("unexpected group view")
	}
	view.Template.LoginAudit = true
	change := agent.PolicyChange{Scope: "group", ScopeKey: view.Scope, Version: &view.Version, Policy: view.Template}
	call("PUT", base+"/policy", change, 200)
	call("PUT", base+"/policy", change, 409)
	call("PUT", base+"/policy", map[string]any{"scope": "host", "version": 0}, 400)
	var status struct {
		Health  agent.DefenseReport
		Desired struct {
			Source, Hash string
			Revision     uint
			LoginAudit   bool
		}
	}
	if err := json.Unmarshal(call("GET", base, nil, 200), &status); err != nil {
		t.Fatal(err)
	}
	if status.Health.Status != "offline" || status.Desired.Source != "group:test" || status.Desired.Hash == "" || !status.Desired.LoginAudit || status.Desired.Revision == 0 {
		t.Fatal("offline host must have a desired policy but no verification")
	}
	call("POST", base+"/audit/all", nil, 400)
	call("POST", base+"/action", map[string]any{"action": "permissions", "index": 0}, 400)
	row := model.DefenseEvent{HostID: 1, Kind: "ssh_failed", IP: "2001:db8::1", Category: "login", UID: "demo", State: "open", Time: time.Now().UTC()}
	if err := h.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	review := map[string]any{"state": "resolved", "note": "reviewed"}
	call("POST", "/api/hosts/2/defense/events/1/review", review, 404)
	call("GET", "/api/hosts/2/defense/events/1", nil, 404)
	call("POST", base+"/events/1/review", review, 200)
	var result agent.DefenseDetail
	if err := json.Unmarshal(call("GET", base+"/events/1", nil, 200), &result); err != nil {
		t.Fatal(err)
	}
	if result.Event.State != "resolved" || len(result.History) != 1 || result.History[0].Note != "reviewed" {
		t.Fatal("review history missing")
	}
	var page agent.DefensePage
	if err := json.Unmarshal(call("GET", base+"/events?category=login&q=2001%3Adb8", nil, 200), &page); err != nil || page.Total != 1 {
		t.Fatal("IPv6 search failed")
	}
}

// 走真实的 Agent 接入路由和 HTTP 查询，使用本地 WebSocket 对端模拟 Agent 帧。
func TestDefenseHTTPBatchAcknowledgement(t *testing.T) {
	h := newDefenseServer(t)
	if err := h.db.Create(&model.SshHost{ID: 1, OS: "linux"}).Error; err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.s.r)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/agent/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	send := func(frame map[string]any) {
		t.Helper()
		if err := wsjson.Write(ctx, conn, frame); err != nil {
			t.Fatal(err)
		}
	}
	read := func(kind string) map[string]any {
		t.Helper()
		var frame map[string]any
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			t.Fatal(err)
		}
		if frame["type"] != kind {
			t.Fatalf("expected %s, got %v", kind, frame["type"])
		}
		return frame
	}
	send(map[string]any{"type": "hello", "token": h.s.Agent.IssueBootstrap(1), "agentId": "demo", "proto": agent.Proto, "os": "linux", "caps": []string{"defense", "defense_v2"}})
	if read("welcome")["defenseAck"] != true {
		t.Fatal("reliable delivery not negotiated")
	}
	cmd := read("cmd")
	params, ok := cmd["params"].(map[string]any)
	if !ok || cmd["kind"] != "defense_policy" || params["hash"] == nil {
		t.Fatal("expected initial policy sync")
	}
	ack, _ := json.Marshal(map[string]any{"hash": params["hash"], "persisted": true})
	send(map[string]any{"type": "cmdResult", "id": cmd["id"], "kind": cmd["kind"], "ok": true, "output": string(ack)})

	// 在第二条写入时令整个批次回滚；下一帧的 ACK 作为有序屏障，无需靠超时推断未确认。
	if err := h.db.Exec(`CREATE TRIGGER reject_second BEFORE INSERT ON defense_events WHEN NEW.user = 'second' BEGIN SELECT RAISE(ABORT, 'test'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	event := func(id, user string) agent.Event {
		return agent.Event{UID: strings.Repeat(id, 32), Kind: "ssh_bruteforce", Severity: "warn", User: user}
	}
	batch := map[string]any{"type": "defense_batch", "batch": strings.Repeat("a", 32), "events": []agent.Event{event("1", "first"), event("2", "second")}}
	marker := map[string]any{"type": "defense_batch", "batch": strings.Repeat("b", 32), "events": []agent.Event{event("3", "marker")}}
	check := func(sent map[string]any, want int64) {
		t.Helper()
		send(sent)
		if read("defense_ack")["batch"] != sent["batch"] {
			t.Fatal("acknowledged an uncommitted batch")
		}
		resp := h.do(t, "GET", "/api/hosts/1/defense/events?state=pending", nil)
		var page agent.DefensePage
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &page) != nil || page.Total != want {
			t.Fatalf("after ACK: status=%d events=%d want=%d", resp.Code, page.Total, want)
		}
	}
	send(batch)
	check(marker, 1)
	if err := h.db.Exec("DROP TRIGGER reject_second").Error; err != nil {
		t.Fatal(err)
	}
	check(batch, 3)
	check(batch, 3) // 丢失 ACK 后再发同一批，不能新增待处理事件。
}

func TestDefenseLocalizedEvidence(t *testing.T) {
	for _, loc := range []i18n.Locale{i18n.ZH, i18n.EN} {
		for _, id := range []string{"ssh.rootContext", "ssh.permitrootlogin", "account.keys", "startup.items", "network.listener", "web.hit", "software.cache", "system.aslr", "docker.network"} {
			r := localizedAudit(loc, agentproto.AuditResult{Findings: []agentproto.Finding{{ID: id, Value: "unchanged", Source: "/example"}}})
			f := r.Findings[0]
			if f.Name == "" || f.Advice == "" || f.Value != "unchanged" || f.Source != "/example" {
				t.Fatalf("%s: incomplete rule %s", loc, id)
			}
		}
	}
}
