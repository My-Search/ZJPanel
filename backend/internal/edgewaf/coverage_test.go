package edgewaf

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

func TestBodyCoverageRequiresCompletedInspection(t *testing.T) {
	basic := checkedEngine(t, policy())
	extended := checkedEngine(t, enhancedPolicy("observe"))
	q := sample()
	q.Method, q.Protocol, q.Scheme = "POST", "HTTP/2.0", "https"
	v := snapshot{}
	for _, tc := range []struct {
		engine             *Engine
		media, body        string
		inspected, partial bool
	}{
		{basic, "application/json", `{"items":[{"count":3}]}`, false, false},
		{extended, "application/json", `{"items":[{"count":3}]}`, true, false},
		{extended, "application/json", `{"items":`, false, true},
		{extended, "application/json", `{"text":"` + strings.Repeat("a", maxFieldBytes+1) + `"}`, false, true},
		{extended, "application/octet-stream", "binary", false, false},
		{extended, "text/xml", `<doc>test</doc>`, true, false},
	} {
		q.Headers.Set("Content-Type", tc.media)
		q.Body = []byte(tc.body)
		d := tc.engine.Evaluate(q, time.Now())
		if d.BodyInspected != tc.inspected || d.Event.Partial != tc.partial {
			t.Fatalf("%s: inspected=%t partial=%t", tc.media, d.BodyInspected, d.Event.Partial)
		}
		v.record(q, d, time.Now())
	}
	if got := v.traffic[q.Site]; got.Bodies != 6 || got.Inspected != 2 || got.HTTP2Inspected != 2 || got.Skipped != 2 {
		t.Fatalf("received bodies must not be counted as completed: %+v", got)
	}
}

func TestCoverageOnlyFlagsOutstandingReceiptsFromRunningRevision(t *testing.T) {
	dir := t.TempDir()
	cfg := &pkg.Config{DataDir: dir, NginxPrefix: dir}
	m, err := New(cfg, nginx.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	data, err := json.Marshal(policy())
	if err != nil {
		t.Fatal(err)
	}
	live := Revision{Data: data, Published: true}
	if err := m.db.Create(&live).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rows := []Event{
		{ID: "current", Time: now.Add(-time.Minute), Revision: live.ID, Outcome: "requested", Status: 403},
		{ID: "pending", Time: now, Revision: live.ID, Outcome: "requested", Status: 403},
		{ID: "confirmed", Time: now.Add(-time.Hour), Revision: live.ID, Outcome: "blocked", Status: 403},
		{ID: "prior", Time: now.Add(-time.Minute), Revision: live.ID - 1, Outcome: "requested", Status: 403},
		{ID: "old", Time: now.Add(-25 * time.Hour), Revision: live.ID, Outcome: "requested", Status: 403},
	}
	if err := m.db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	report, err := m.Coverage()
	if err != nil || report.Unconfirmed != 1 {
		t.Fatal(report, err)
	}
	if err := newStream(m.Store).flush(nil, []receipt{{"current", 403}}); err != nil {
		t.Fatal(err)
	}
	report, err = m.Coverage()
	if err != nil || report.Unconfirmed != 0 {
		t.Fatal(report, err)
	}
}

func TestNormalBusinessWithExtendedInspection(t *testing.T) {
	e := checkedEngine(t, enhancedPolicy("block"))
	for _, tc := range []struct{ name, method, uri, media, body string }{
		{"article", "POST", "/wp-json/wp/v2/posts", "application/json", `{"content":"<p>SQL tutorial: SELECT title FROM posts</p>","title":"你好 🌍"}`},
		{"editor", "POST", "/wp-admin/admin-ajax.php", "application/x-www-form-urlencoded", "action=save&data%5Btitle%5D=Vue+%26+React"},
		{"order", "POST", "/api/order", "application/json", `{"items":[{"id":12,"description":"8/12 限时折扣 🎁"}],"coupon":null,"total":45.99}`},
		{"support", "POST", "/support", "text/plain", "Copy and paste a line here.\nHow to select a date?"},
		{"oauth", "GET", "/callback?state=example&redirect_uri=https%3A%2F%2Fexample.org%2Fhome", "", ""},
		{"webhook", "POST", "/hooks", "application/vendor+json", `{"event":"paid","account":{"displayName":"O'Reilly"}}`},
		{"stream", "GET", "/feed?lang=zh", "", ""},
		{"file", "PUT", "/files/part", "application/octet-stream", "\x00\x00\xff"},
		{"websocket", "GET", "/socket", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sample()
			q.Method, q.URI, q.Body = tc.method, tc.uri, []byte(tc.body)
			q.Path, _, _ = strings.Cut(tc.uri, "?")
			if tc.media != "" {
				q.Headers.Set("Content-Type", tc.media)
			}
			switch tc.name {
			case "stream":
				q.Headers.Set("Accept", "text/event-stream")
			case "websocket":
				q.Headers.Set("Upgrade", "websocket")
				q.Headers.Set("Connection", "Upgrade")
			case "file":
				q.Headers.Set("Content-Range", "bytes 0-2/30")
			}
			if d := e.Evaluate(q, time.Now()); d.Code != 0 || d.Event.Partial {
				t.Fatalf("normal request unexpectedly interrupted: %+v", d.Event)
			}
		})
	}
}

func BenchmarkExtendedJSON(b *testing.B) {
	e, err := Compile(b.TempDir(), enhancedPolicy("block"))
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	q := sample()
	q.Headers = http.Header{"Content-Type": {"application/json"}}
	q.Method = "POST"
	q.Body = []byte(`{"items":[{"id":1,"quantity":2,"price":10.5}],"message":"请在上午派送"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if d := e.Evaluate(q, time.Now()); d.Code != 0 || !d.BodyInspected {
			b.Fatal(d.Event)
		}
	}
}
