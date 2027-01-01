package edgewaf

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/wafdetect"
)

func enhancedPolicy(mode string) Config {
	c := policy()
	p := c.Profiles["live"]
	p.Inspection = mode
	p.RuleModes = defaultRuleModes()
	for _, id := range []int{wafdetect.RFI, wafdetect.SSRF, wafdetect.XXE, wafdetect.SSTI, wafdetect.LDAP, wafdetect.XPath} {
		p.RuleModes[id] = "block"
	}
	c.Profiles["live"] = p
	return c
}
func checkedEngine(t *testing.T, c Config) *Engine {
	t.Helper()
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}
func TestContentOptInAndRedaction(t *testing.T) {
	old, observe, block := checkedEngine(t, policy()), checkedEngine(t, enhancedPolicy("observe")), checkedEngine(t, enhancedPolicy("block"))
	now := time.Now()
	for _, tt := range []struct {
		media, body, where, arg string
		rule                    int
	}{
		{"application/json", `{"items":[{"q":"normal","q":"1' OR 1=1--"}]}`, "json", "items[].q", RuleSQLi},
		{"application/json", `{"url":"http://169.254.169.254/"}`, "json", "url", wafdetect.SSRF},
		{"application/problem+json", `{"file":"https://files.invalid/t.php"}`, "json", "file", wafdetect.RFI},
		{"text/xml", `<doc><q>1' OR 1=1--</q></doc>`, "xml", "doc/q", RuleSQLi},
		{"application/xml", `<!DOCTYPE doc [<!ENTITY sample 'text'>]><doc/>`, "xml", "", wafdetect.XXE},
		{"text/plain", "1' OR 1=1--", "text", "", RuleSQLi},
		{"application/json", `{"tpl":"{{ __globals__ }}"}`, "json", "tpl", wafdetect.SSTI},
	} {
		q := sample()
		q.Method = "POST"
		q.Headers.Set("Content-Type", tt.media)
		q.Body = []byte(tt.body)
		if d := old.Evaluate(q, now); d.Code != 0 || d.Event.Reason != "" {
			t.Fatalf("implicit opt-in: %+v", d)
		}
		for i, e := range []*Engine{observe, block} {
			d := e.Evaluate(q, now)
			ev := d.Event
			if d.Code != []int{0, 403}[i] || ev.Location != tt.where || ev.Param != tt.arg || ev.Rule != tt.rule {
				t.Fatalf("%s: %+v", tt.media, d)
			}
			b, _ := json.Marshal(ev)
			if bytes.Contains(b, []byte("169.254")) || bytes.Contains(b, []byte("OR 1=")) {
				t.Fatal("raw content saved")
			}
		}
	}
	q := sample()
	q.Headers.Set("Content-Type", "application/json")
	for _, body := range []string{`{"q":"How to sleep (better)","title":"订单 | ID: 12","code":"time.sleep(1)"}`, `{"url":"http://localhost:9000/"}`, `{"filter":{"$ne":"test"}}`, `{"html":"<b>hello</b>"}`} {
		q.Body = []byte(body)
		if d := block.Evaluate(q, now); d.Code != 0 {
			t.Fatal(d)
		}
	}
}

func TestFieldBudgetAndExceptionBoundary(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	q := sample()
	q.Method = "POST"
	q.Headers.Set("Content-Type", "application/json")
	q.Body = []byte(`{"q":"1' OR 1=1--"}`)
	c := enhancedPolicy("block")
	c.Exceptions = []Exception{{Site: q.Site, Path: q.Path, Method: q.Method, Rule: RuleSQLi, Arg: "q", Location: "json", Expires: now.Unix() + 60}}
	e := checkedEngine(t, c)
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatal(d)
	}
	if d := e.Evaluate(q, now.Add(time.Minute)); d.Code != 403 {
		t.Fatal("expired exception")
	}
	q.URI += "?q=1%27+OR+1%3D1--"
	if d := e.Evaluate(q, now); d.Event.Location != "query" || d.Code != 403 {
		t.Fatal(d)
	}
	q.URI = q.Path
	q.Body = []byte(strings.Repeat("[", 40) + "0" + strings.Repeat("]", 40))
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatal("complexity must not reject by default", d)
	}
	pStrict := c.Profiles["live"]
	pStrict.TimeoutMode = "block"
	c.Profiles["live"] = pStrict
	if d := checkedEngine(t, c).Evaluate(q, now); d.Code != 403 || d.Event.Reason != "complexity" {
		t.Fatal(d)
	}
	q.Body = []byte(`{}`)
	q.Headers.Add("Content-Type", "text/plain")
	if d := e.Evaluate(q, now); d.Event.Rule != wafdetect.Protocol {
		t.Fatal(d)
	}
	q.Headers.Del("Content-Type")
	q.Headers.Set("Cookie", "id=normal; name=test")
	q.Headers.Set("X-Field", "1' OR 1=1--")
	if d := e.Evaluate(q, now); d.Event.Location != "header" {
		t.Fatal(d)
	}
	q.Headers.Del("X-Field")
	q.Headers.Set("Cookie", "a=normal; a=<script>alert(1)</script>")
	if d := e.Evaluate(q, now); d.Event.Location != "cookie" || d.Event.Rule != RuleXSS {
		t.Fatal(d)
	}
}

func TestAccessConditionsAndRuleModes(t *testing.T) {
	c := enhancedPolicy("block")
	p := c.Profiles["live"]
	p.RuleModes = map[int]string{RuleSQLi: "observe"}
	c.Profiles["live"] = p
	c.Rules = []Rule{{Name: "protected", Action: "deny", Conditions: []Condition{{"header", "x-channel", "^web$"}, {"query", "k", "^yes$"}, {"cookie", "session", "^guest$"}, {"json", "account.type", "^member$"}}}}
	q := sample()
	q.Headers.Set("Content-Type", "application/json")
	q.Body = []byte(`{"account":{"type":"member"}}`)
	q.URI += "?k=no&k=yes"
	q.Headers.Set("Cookie", "session=guest")
	e := checkedEngine(t, c)
	if d := e.Evaluate(q, time.Now()); d.Code != 0 {
		t.Fatal(d)
	}
	q.Headers.Set("X-Channel", "web")
	if d := e.Evaluate(q, time.Now()); d.Event.Custom != "protected" || d.Code != 403 {
		t.Fatal(d)
	}
	q.Headers.Del("X-Channel")
	q.URI = q.Path + "?q=1%27+OR+1%3D1--"
	if d := e.Evaluate(q, time.Now()); d.Code != 0 || d.Event.Outcome != "observe" {
		t.Fatal(d)
	}
	q.Body = []byte(`{"q":"<script>alert(1)</script>"}`)
	if d := e.Evaluate(q, time.Now()); d.Code != 403 || d.Event.Rule != RuleXSS || len(d.Event.Evidence) != 2 {
		t.Fatal(d)
	}
	c.Rules[0].Conditions[0].Pattern = "["
	if c.validate() == nil {
		t.Fatal("invalid pattern accepted")
	}
}

func TestUploadFieldsAndSniffedType(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("q", "1' OR 1=1--")
	f, _ := w.CreateFormFile("photo", "photo.jpg")
	_, _ = f.Write([]byte("plain text"))
	_ = w.Close()
	q := sample()
	q.Body = body.Bytes()
	q.Headers.Set("Content-Type", w.FormDataContentType())
	c := enhancedPolicy("block")
	if d := checkedEngine(t, c).Evaluate(q, time.Now()); d.Event.Location != "multipart" || d.Code != 403 {
		t.Fatal(d)
	}
	p := c.Profiles["live"]
	p.MimeTypes = []string{"image/jpeg"}
	c.Profiles["live"] = p
	if d := checkedEngine(t, c).Evaluate(q, time.Now()); d.Event.Reason != "file_mime" || d.Code != 403 {
		t.Fatal(d)
	}
}

func TestScopeRateAndConcurrency(t *testing.T) {
	c := policy()
	p := c.Profiles["live"]
	p.MaxConcurrent = 12
	p.MaxPerIP = 4
	p.ScopeRate = 1
	p.OnLimit = "ban"
	p.Burst = 0
	p.FailOpen = true
	c.Profiles["live"] = p
	c.Routes = []Route{{Site: "a.example.org", Prefix: "/public", Profile: "live"}}
	e := checkedEngine(t, c)
	now := time.Now()
	q := sample()
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatal(d)
	}
	q.IP = "192.0.2.5"
	if d := e.Evaluate(q, now); d.Code != 429 || !d.Event.BanUntil.IsZero() || d.Event.Reason != "scope_rate" {
		t.Fatal("a shared limit cannot establish individual fault", d)
	}
	if d := e.Evaluate(q, now.Add(time.Second)); d.Code != 0 {
		t.Fatal("unexpected ban after aggregate limit", d)
	}
	q.Path = "/public"
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatal(d)
	}
	conf, inc, err := render(c, 1, "/run/waf.sock", "/app")
	if err != nil || !strings.Contains(conf, "open:1048576:4:12:1") || !strings.Contains(inc, "limit_conn zjp_con_total_12 12;") || !strings.Contains(inc, "limit_conn_status 429;") {
		t.Fatal(conf, inc, err)
	}
	w := worker{}
	if !w.reserve(bodyBudget) || w.reserve(1) {
		t.Fatal("memory budget")
	}
}
func TestCoverageChecksAndRealSamples(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site.conf")
	line := nginx.SecurityIncludeLine("/etc/nginx")
	panel := nginx.PanelSecurityIncludeLine("/etc/nginx")
	for text, want := range map[string]string{
		"#" + line + "\n server_name foo;":                               "missing",
		"server_name foo;\n" + line:                                      "present",
		"server_name foo;\n" + panel:                                     "panel",
		"server_name foo;\n" + line + "\nserver_name foo;":               "partial",
		"server_name foo;\n" + line + "\n" + line + "\nserver_name foo;": "partial",
		"server_name foo;\n" + panel + "\nserver_name bar;":              "partial",
	} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if got := includeState(path, "/etc/nginx"); got != want {
			t.Fatal(got, want)
		}
	}
	var s snapshot
	q := sample()
	q.BodySkipped = true
	q.Scheme = "https"
	q.Protocol = "HTTP/2.0"
	q.Headers = http.Header{}
	s.record(q, Decision{}, time.Now())
	v := s.traffic[q.Site]
	if v.HTTPS != 1 || v.Skipped != 1 || v.HTTP2 != 1 || v.Bodies != 0 {
		t.Fatal(v)
	}
}
