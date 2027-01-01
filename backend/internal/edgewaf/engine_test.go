package edgewaf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sample() Request {
	return Request{Site: "a.example.org", IP: "192.0.2.1", Method: "GET", Path: "/products", URI: "/products", Protocol: "HTTP/1.1", Port: 1234, ServerIP: "127.0.0.1", ServerPort: 443, Headers: http.Header{"Host": {"a.example.org"}, "Accept": {"text/html"}, "User-Agent": {"Mozilla/5.0"}}}
}
func policy() Config {
	c := Defaults()
	p := c.Profiles["standard"]
	p.Mode = "block"
	p.RuleModes = defaultRuleModes()
	p.RuleModes[RuleDangerousMethod] = "block"
	c.Profiles["live"] = p
	c.Sites["a.example.org"] = "live"
	return c
}
func TestPreciseDetection(t *testing.T) {
	c := policy()
	c.Routes = []Route{{"a.example.org", "/observe", "", "standard"}, {"a.example.org", "/ignore", "", "off"}}
	c.Exceptions = []Exception{{Site: "a.example.org", Path: "/editor", Method: "POST", Rule: RuleSQLi, Arg: "text", Location: "form"}}
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	now := time.Now()
	run := func(method, target, contentType string, body []byte) Decision {
		t.Helper()
		q := sample()
		q.Method = method
		q.URI = target
		q.Path = target
		if i := strings.IndexByte(target, '?'); i >= 0 {
			q.Path = target[:i]
		}
		if contentType != "" {
			q.Headers.Set("Content-Type", contentType)
			q.Body = body
		}
		return e.Evaluate(q, now)
	}
	allow := []struct {
		name, method, target, contentType, body string
	}{
		{"normal query", "GET", "/products?lang=zh-CN&page=2&q=system+design", "", ""},
		{"select words in search", "GET", "/products?q=select+title+from+book", "", ""},
		{"quotes and code words in search", "GET", "/products?q=O%27Reilly+%22hello%22+%3Cvector%3E+C%2B%2B", "", ""},
		{"chat JSON with SQL and HTML text", "POST", "/v1/chat/completions", "application/json", `{"messages":[{"role":"user","content":"请解释 SQL 注入 ' OR 1=1 --、DROP TABLE users 和 <script>alert(1)</script>"}]}`},
		{"JSON with BOM", "POST", "/api/chat", "application/json", "\xef\xbb\xbf{\"ok\":true}"},
		{"login form password id", "POST", "/login.php", "application/x-www-form-urlencoded", "pass=id&user=alice"},
		{"backslash in ordinary path", "GET", "/files/a%5Cb", "", ""},
		{"JSON code sample", "POST", "/api/chat", "application/json; charset=utf-8", `{"content":"Runtime.getRuntime().exec(\"ls\"); ../../etc/passwd; ;cat /etc/passwd"}`},
	}
	for _, tc := range allow {
		d := run(tc.method, tc.target, tc.contentType, []byte(tc.body))
		if d.Code != 0 || tc.name != "backslash in ordinary path" && (d.Event.Outcome != "allow" || d.Event.Reason != "") {
			t.Fatalf("%s: %+v", tc.name, d)
		}
	}
	// 畸形 JSON 不是精确攻击证据：即使全局处于拦截模式，默认也只观察。
	if d := run("POST", "/api/chat", "application/json", []byte(`{"unfinished":`)); d.Code != 0 || d.Event.Outcome != "observe" || d.Event.Reason != "parse" {
		t.Fatalf("malformed JSON should observe by default: %+v", d)
	}
	block := []struct {
		name, method, target, contentType, body string
		rule                                    int
		param, reason                           string
	}{
		{"dangerous method", "TRACE", "/products", "", "", RuleDangerousMethod, "", "bad_method"},
		{"encoded traversal", "GET", "/download/%2e%2e/%2e%2e/etc/passwd", "", "", RulePathTraversal, "", "traversal"},
		{"sensitive file", "GET", "/.env", "", "", RuleSensitivePath, "", "sensitive_path"},
		{"SQLi query", "GET", "/products?id=1%27+OR+1%3D1--", "", "", RuleSQLi, "id", "sqli"},
		{"SQLi union", "GET", "/search?q=1+UNION+SELECT+username,password+FROM+users", "", "", RuleSQLi, "q", "sqli"},
		{"XSS query", "GET", "/search?q=%3Cscript%3Ealert(1)%3C/script%3E", "", "", RuleXSS, "q", "xss"},
		{"RCE query", "GET", "/api?x=;cat+/etc/passwd", "", "", RuleRCE, "x", "rce"},
		{"LFI query", "GET", "/download?file=../../etc/passwd", "", "", RuleLFI, "file", "lfi"},
		{"webshell probe", "POST", "/upload.php?cmd=whoami", "", "", RuleWebshell, "cmd", "webshell"},
	}
	for _, tc := range block {
		d := run(tc.method, tc.target, tc.contentType, []byte(tc.body))
		if d.Code != 403 || d.Event.Outcome != "requested" || d.Event.Reason != tc.reason || d.Event.Rule != tc.rule || d.Event.Param != tc.param {
			t.Fatalf("%s: %+v", tc.name, d)
		}
	}
	// 观察与关闭路由：命中只记录不拦截，关闭完全不产生事件。
	d := run("POST", "/observe", "application/json", []byte(`{"unfinished":`))
	if d.Code != 0 || d.Event.Outcome != "observe" || d.Event.Reason != "parse" {
		t.Fatalf("observe: %+v", d)
	}
	d = run("POST", "/ignore", "application/json", []byte(`{"unfinished":`))
	if d.Code != 0 || d.Event.Outcome != "" {
		t.Fatalf("off: %+v", d)
	}
	// 参数级例外只放行精确的站点、方法、路径、规则和参数组合。
	form := []byte("text=1%27+OR+%271%27%3D%271&other=1%27+OR+%271%27%3D%271")
	d = run("POST", "/editor", "application/x-www-form-urlencoded", form)
	if d.Code != 403 || d.Event.Rule != RuleSQLi || d.Event.Param != "other" {
		t.Fatalf("exception must not cover sibling param: %+v", d)
	}
	d = run("POST", "/editor", "application/x-www-form-urlencoded", []byte("text=1%27+OR+%271%27%3D%271"))
	if d.Code != 0 || d.Event.Outcome != "allow" {
		t.Fatalf("exact exception: %+v", d)
	}
	d = run("POST", "/other", "application/x-www-form-urlencoded", []byte("text=1%27+OR+%271%27%3D%271"))
	if d.Code != 403 || d.Event.Rule != RuleSQLi {
		t.Fatalf("exception must not leak to path: %+v", d)
	}
}

func TestNormalFormAndUpload(t *testing.T) {
	e, err := Compile(t.TempDir(), policy())
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	q := sample()
	q.Method = "POST"
	q.Path, q.URI = "/catalog", "/catalog?lang=zh-CN&page=2"
	check := func(contentType string, body []byte) {
		t.Helper()
		q.Headers.Set("Content-Type", contentType)
		q.Headers.Set("Content-Length", strconv.Itoa(len(body)))
		q.Body = body
		if d := e.Evaluate(q, time.Now()); d.Code != 0 || d.Event.Outcome != "allow" {
			t.Fatalf("unexpected decision for %s: %+v", contentType, d.Event)
		}
	}
	check("application/x-www-form-urlencoded", []byte("title=%E4%B9%A6%E7%AD%BE&amount=15.99&tags=travel&tags=history"))
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("attachment", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write([]byte("Meeting notes")); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	check(w.FormDataContentType(), body.Bytes())
}

func TestUpload(t *testing.T) {
	q := sample()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, _ := w.CreateFormFile("logo", "logo.txt")
	_, _ = f.Write([]byte("hello"))
	w.Close()
	q.Body = b.Bytes()
	q.Headers.Set("Content-Type", w.FormDataContentType())
	p := Profile{Files: 1, Extensions: []string{"txt"}}
	if got := inspectFiles(q, p); got != "" {
		t.Fatal(got)
	}
	p.Files = 0
	if inspectFiles(q, p) != "file_count" {
		t.Fatal("应禁用上传")
	}
	p.Files = 1
	p.Extensions = []string{"png"}
	if inspectFiles(q, p) != "file_type" {
		t.Fatal("应检查扩展名")
	}
}
func TestScopeLimitReview(t *testing.T) {
	c := policy()
	c.Routes = []Route{{"a.example.org", "/order", "", "standard"}, {"a.example.org", "/order", "PUT", "live"}}
	if name, _ := c.resolve("a.example.org", "/order/42", "PUT"); name != "live" {
		t.Fatal(name)
	}
	if name, _ := c.resolve("b.example.org", "/order/42", "PUT"); name != "off" {
		t.Fatal(name)
	}
	bad := policy()
	bad.Sites["space here"] = "live"
	if bad.validate() == nil {
		t.Fatal("invalid site")
	}
	var l limiter
	now := time.Now()
	p := Profile{Rate: 2}
	if limited, _ := l.check("site", "a", p, now); limited {
		t.Fatal("first")
	}
	if limited, _ := l.check("site", "a", p, now); !limited {
		t.Fatal("burst")
	}
	if limited, _ := l.check("site", "a", p, now.Add(time.Second)); limited {
		t.Fatal("refill")
	}
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := newStream(s)
	hit := Event{ID: "event1", Site: "a", Time: now, Status: 403, Outcome: "requested"}
	if err = b.flush([]Event{hit, {Time: now, Site: "a", Outcome: "allow"}}, []receipt{{"event1", 404}}); err != nil {
		t.Fatal(err)
	}
	r, err := s.Report("a", 1)
	if err != nil || r.Unconfirmed != 1 || r.Checks != 2 || r.Blocked != 0 {
		t.Fatal(r, err)
	}
	if err = b.flush(nil, []receipt{{"event1", 403}}); err != nil {
		t.Fatal(err)
	}
	if err = s.Review("event1", "verified"); err != nil {
		t.Fatal(err)
	}
	r, err = s.Report("a", 1)
	if err != nil || r.Reviews != 1 || r.Blocked != 1 || r.Unconfirmed != 0 {
		t.Fatal(r, err)
	}
}
func TestWorkerKeepsPublishedSnapshot(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w := &worker{stream: newStream(s), cache: map[uint]*snapshot{}}
	defer func() {
		for _, snap := range w.cache {
			snap.e.Close()
		}
	}()
	data, err := json.Marshal(Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var live uint
	for i := range 4 {
		r := Revision{Data: data, Published: i == 0}
		if err := s.db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		if r.Published {
			live = r.ID
		}
		_, release, err := w.acquire(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if w.cache[live] == nil || w.cache[r.ID] == nil || len(w.cache) > 2 {
			t.Fatal("repeated preflight displaced published or candidate snapshot")
		}
		if !r.Published {
			if err := s.db.Delete(&r).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestWorkerSocket(t *testing.T) {
	data := t.TempDir()
	sock := filepath.Join(data, "w.sock")
	s, err := Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := policy()
	c.Rules = []Rule{{Name: "maintenance", Action: "deny", Prefix: "/closed"}}
	b, _ := json.Marshal(c)
	if err = s.db.Create(&Revision{Data: b, Published: true}).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, data, sock) }()
	defer cancel()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatal(err)
		default:
		}
		if line, _ := command(sock, "health", time.Second); line != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker not ready")
		}
		time.Sleep(25 * time.Millisecond)
	}
	rid := strings.Repeat("ab", 16)
	line, err := command(sock, "check 1 ip=192.0.2.1&site=a.example.org&method=GET&uri=/closed&path=/closed&scheme=https&rewritten=1&protocol=HTTP%2F2.0&rid="+rid+"\tHost=a.example.org", time.Second)
	if err != nil || !strings.HasPrefix(line, "403 ") {
		t.Fatal(line, err)
	}
	_, _ = command(sock, "ack "+strings.Fields(line)[1]+" 403", time.Second)
	line, err = command(sock, "coverage 1", time.Second)
	var seen map[string]Traffic
	if err != nil || json.Unmarshal([]byte(line), &seen) != nil {
		t.Fatalf("invalid coverage response: %v", err)
	}
	v := seen["a.example.org"]
	if v.Rewritten != 1 || v.HTTPS != 1 || v.HTTP2 != 1 || v.HTTP != 0 {
		t.Fatalf("incorrect socket coverage: %+v", v)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r, err := s.Report("", 1)
	if err != nil || r.Blocked != 1 {
		t.Fatal(r, err)
	}
	filter := EventFilter{RequestID: rid, Days: 1, Outcome: "blocked", Rule: "maintenance", Path: "closed"}
	if rows, err := s.SearchEvents(filter); err != nil || len(rows) != 1 || rows[0].Action != "deny" {
		t.Fatal("request ID must link to the confirmed event", rows, err)
	}
	filter.RequestID = strings.Repeat("cd", 16)
	if rows, err := s.SearchEvents(filter); err != nil || len(rows) != 0 {
		t.Fatal("must not infer correlation from time or IP", rows, err)
	}
}
func BenchmarkEvaluate(b *testing.B) {
	e, err := Compile(b.TempDir(), policy())
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	q := sample()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Evaluate(q, time.Now())
	}
}
