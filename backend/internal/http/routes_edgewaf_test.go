package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/waf"
)

func TestWafTimelineKeepsRequestAndScope(t *testing.T) {
	dir := t.TempDir()
	cfg := &pkg.Config{DataDir: dir, NginxPrefix: dir}
	manager, err := edgewaf.New(cfg, nginx.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	open := func(path string) *gorm.DB {
		t.Helper()
		db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	logs := open(":memory:")
	if err := logs.AutoMigrate(&model.WafHit{}); err != nil {
		t.Fatal(err)
	}
	const site, ip, rid = "docs.example.org", "192.0.2.5", "1234567890abcdef1234567890abcdef"
	now := time.Now().Truncate(time.Second)
	live := edgewaf.Event{
		ID: "inline", RequestID: rid, Site: site, IP: ip, Time: now, Path: "/editor",
		RuleIDs: "910200", Reason: "sqli", Action: "log", Outcome: "observe",
		Revision: 9, Location: "query", Param: "title", Confidence: "high",
	}
	if err := open(filepath.Join(dir, "waf", "edge.db")).Create(&live).Error; err != nil {
		t.Fatal(err)
	}
	hit := model.WafHit{
		RequestID: rid, Site: site, IP: ip, Time: now.Add(time.Second), Path: "/editor?title=fixture",
		RuleID: "sqli", Detector: 910200, Revision: 9, Location: "query", Param: "title", Confidence: "high",
		Action: "block", Outcome: "cancelled", Count: 2, BanSite: site,
	}
	other := hit
	other.RequestID = strings.Repeat("a", 32)
	if err := logs.Create(&[]model.WafHit{hit, other}).Error; err != nil {
		t.Fatal(err)
	}
	s := &Server{EdgeWAF: manager, WAF: waf.New(cfg, nil, logs)}
	t.Cleanup(s.WAF.Close)
	r := gin.New()
	s.registerEdgeRoutes(r.Group("/edge"))
	query := func(filter string) []timelineRow {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/edge/timeline?requestId="+rid+filter, nil))
		var rows []timelineRow
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || strings.Contains(w.Body.String(), "fixture") {
			t.Fatalf("timeline response invalid or unredacted: %d", w.Code)
		}
		return rows
	}
	rows := query("&site=" + site + "&rule=910200")
	if len(rows) != 2 || rows[0].Source != "log" || rows[0].Count != 2 || rows[0].BanSite != site || rows[0].Outcome != "cancelled" || rows[1].Source != "edge" || rows[1].Outcome != "observe" {
		t.Fatal("incorrect correlation or delivery status", rows)
	}
	for _, row := range rows {
		if row.RequestID != rid || row.Revision != 9 || row.Rule != "910200" || row.Location != "query" || row.Param != "title" || row.Confidence != "high" {
			t.Fatal("missing shared evidence", row)
		}
	}
	if len(query("&site=other.example.org")) != 0 || len(query("&rule=9102")) != 0 {
		t.Fatal("unrelated sites or partial rule numbers must not match")
	}
	pack := edgewaf.Event{ID: "pack", RequestID: rid, Time: now, Site: site, IP: ip, Custom: "verify", Pack: "browser", PackVersion: 1, Action: "captcha", Outcome: "blocked"}
	if err := open(filepath.Join(dir, "waf", "edge.db")).Create(&pack).Error; err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"verify", "browser@1/verify"} {
		hits := query("&rule=" + rule)
		if len(hits) != 1 || hits[0].Rule != "browser@1/verify" || hits[0].Outcome != "blocked" || hits[0].Action != "captcha" {
			t.Fatal("missing rule pack receipt")
		}
	}
	if len(query("&rule=browser@2/verify")) != 0 {
		t.Fatal("different pack versions must not match")
	}
	if n, err := manager.CountEvents(edgewaf.EventFilter{Site: site, Days: 1}); err != nil || n != 2 {
		t.Fatal("count events mismatch", n, err)
	}
	if n, err := s.WAF.CountHits(waf.HitFilter{Since: now.Add(-time.Minute)}); err != nil || n != 2 {
		t.Fatal("count hits mismatch", n, err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/edge/log-counts", nil))
	var counts struct{ Timeline, Edge int64 }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &counts) != nil || counts.Edge != 2 || counts.Timeline != 4 {
		t.Fatalf("log counts invalid: %d %s", w.Code, w.Body.String())
	}
}

func TestEdgeWAFAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := &pkg.Config{DataDir: dir, NginxPrefix: dir}
	m, err := edgewaf.New(cfg, nginx.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	r := gin.New()
	s := &Server{EdgeWAF: m, Logmap: &logmap.Service{}}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	s.db = db
	s.registerEdgeRoutes(r.Group("/edge"))
	(&Server{}).registerEdgeRoutes(r.Group("/unavailable"))
	request := func(method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, want)
		}
		return w.Body.String()
	}
	var view edgewaf.View
	if err := json.Unmarshal([]byte(request("GET", "/edge/view", "", 200)), &view); err != nil || view.Config.Default != "off" || view.Active || view.Ready {
		t.Fatalf("initial view: %v", err)
	}
	config, err := json.Marshal(view.Config)
	if err != nil {
		t.Fatal(err)
	}
	// 不在 sites-available 的自管配置也必须出现在接入检查里。
	enabled := filepath.Join(dir, "sites-enabled")
	if err := os.MkdirAll(enabled, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(enabled, "custom.example.org.conf"), []byte("server {\nserver_name custom.example.org;\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var report edgewaf.Coverage
	if err := json.Unmarshal([]byte(request("GET", "/edge/coverage", "", 200)), &report); err != nil || len(report.Sites) != 1 || report.Sites[0].Include != "missing" || report.Sites[0].Last != 0 {
		t.Fatalf("unverified site: %+v %v", report, err)
	}
	c := view.Config
	p := c.Profiles["standard"]
	p.Mode = "block"
	c.Default, c.Profiles["standard"] = "standard", p
	c.Rules = []edgewaf.Rule{{Name: "preview", Action: "deny", Conditions: []edgewaf.Condition{{Location: "json", Name: "order.region", Pattern: "^sample"}}}}
	input := edgewaf.Simulation{Config: c, Site: "custom.example.org", IP: "192.0.2.5", URI: "/order", Method: "POST", Headers: map[string][]string{"Content-Type": {"application/json"}}, Body: `{"order":{"region":"sample-value"}}`}
	payload, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	result := request("POST", "/edge/simulate", string(payload), 200)
	var event edgewaf.Event
	if json.Unmarshal([]byte(result), &event) != nil || event.Outcome != "wouldDeny" || event.Status != 403 || event.Custom != "preview" || strings.Contains(result, "sample-value") {
		t.Fatal("simulation should return the decision only")
	}
	request("POST", "/edge/simulate", strings.Replace(string(payload), "192.0.2.5", "invalid", 1), 400)
	batch := edgewaf.ReplayInput{Config: c, Samples: []edgewaf.ReplaySample{{
		Site: input.Site, IP: input.IP, URI: input.URI, Method: input.Method, Protocol: "HTTP/2.0",
		Headers: input.Headers, Body: input.Body, Expect: "deny",
	}}}
	encoded, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	// 只放宽重放的传输上限，且不能把输入写入线上时间线或返回给前端。
	output := request("POST", "/edge/replay", strings.Repeat(" ", 1<<20)+string(encoded), 200)
	var replay edgewaf.ReplayResult
	if json.Unmarshal([]byte(output), &replay) != nil || len(replay.Rows) != 1 || replay.WouldDeny != 1 || replay.Rows[0].Custom != "preview" || strings.Contains(output, "sample-value") {
		t.Fatal("replay did not return a redacted decision")
	}
	request("POST", "/edge/replay", string(encoded)+" {}", 400)
	request("POST", "/edge/replay", strings.Replace(string(encoded), `"method":`, `"unknown":0,"method":`, 1), 400)
	request("POST", "/edge/replay", `{}`, 400)
	request("POST", "/unavailable/replay", string(encoded), 503)
	request("GET", "/edge/timeline?days=2", "", 400)
	request("GET", "/edge/timeline?days=1", "", 200)
	if got := request("GET", "/edge/timeline?days=1", "", 200); got != "[]" {
		t.Fatal("pack operations must not create timeline events")
	}
	// 独立规则集库：导入幂等、同版不可改写、新增版本递增，且不依赖判定进程在线。
	if got := request("GET", "/edge/packs", "", 200); got != "[]" {
		t.Fatal(got)
	}
	packJSON := `{"name":"orders","version":1,"rules":[{"name":"only","action":"deny","prefix":"/x"}]}`
	request("POST", "/edge/packs/import", packJSON, 200)
	request("POST", "/edge/packs/import", packJSON, 200)
	request("POST", "/edge/packs/import", strings.Replace(packJSON, `"deny"`, `"allow"`, 1), 409)
	request("POST", "/edge/packs/import", `{"name":"bad name","version":1,"rules":[{"name":"x","action":"deny","prefix":"/x"}]}`, 400)
	request("POST", "/edge/packs/import", `{"name":"orders","version":2,"rules":[],"extra":1}`, 400)
	created := request("POST", "/edge/packs", `{"name":"orders","rules":[{"name":"two","action":"deny","prefix":"/y"}]}`, 200)
	var pack edgewaf.RulePack
	if json.Unmarshal([]byte(created), &pack) != nil || pack.Name != "orders" || pack.Version != 2 || len(pack.Rules) != 1 || pack.Rules[0].Name != "two" {
		t.Fatal(created)
	}
	request("POST", "/edge/packs", `{"name":"orders","rules":[]}`, 400)
	var packs []edgewaf.PackInfo
	if json.Unmarshal([]byte(request("GET", "/edge/packs", "", 200)), &packs) != nil || len(packs) != 1 || packs[0].Latest != 2 || len(packs[0].Versions) != 2 || packs[0].Versions[0] != 2 || packs[0].Versions[1] != 1 {
		t.Fatal(packs)
	}
	if got := request("GET", "/edge/packs/orders/2", "", 200); !strings.Contains(got, `"two"`) {
		t.Fatal(got)
	}
	request("GET", "/unavailable/health", "", 503)
	request("GET", "/edge/health", "", 200)
	request("GET", "/edge/report?days=2", "", 400)
	request("GET", "/edge/events?days=7&review=1", "", 200)
	request("GET", "/edge/versions/1", "", 400)
	request("PUT", "/edge/events/missing/review", `{"reason":"sample"}`, 400)
	request("POST", "/edge/preview", string(config), 200)
	request("POST", "/edge/preview", strings.Replace(string(config), `"routes":[]`, `"routes":null`, 1), 400)
	request("POST", "/edge/preview", string(config)+` {}`, 400)
	request("POST", "/edge/preview", strings.Repeat(" ", 1<<20)+string(config), 400)
	request("PUT", "/edge/policy", `{"config":`+string(config)+`}`, 400)
	request("PUT", "/edge/policy", `{"revision":0,"config":`+string(config)+`,"extra":true}`, 400)
	request("PUT", "/edge/policy", `{"revision":0,"config":`+string(config)+`}`, 503)
	if !strings.Contains(request("PUT", "/edge/policy", `{"revision":1,"config":`+string(config)+`}`, 409), "waf.edge.stale") {
		t.Fatal("conflict must be distinguishable from invalid configuration")
	}
}
