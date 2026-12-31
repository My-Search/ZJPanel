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
	c.Profiles["live"] = p
	c.Sites["a.example.org"] = "live"
	return c
}
func TestCRSLifecycle(t *testing.T) {
	c := policy()
	c.Routes = []Route{{"a.example.org", "/observe", "", "standard"}, {"a.example.org", "/ignore", "", "off"}}
	c.Exceptions = []Exception{{"a.example.org", "/editor", "POST", 941100, "text"}}
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	q := sample()
	now := time.Now()
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Outcome != "allow" {
		t.Fatalf("normal: %+v", d)
	}
	q.Method = "POST"
	q.Headers.Set("Content-Type", "application/json")
	q.Body = []byte(`{"title":"hello"}`)
	q.Headers.Set("Content-Length", strconv.Itoa(len(q.Body)))
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Outcome != "allow" {
		t.Fatalf("JSON: %+v", d)
	}
	q.Body = []byte(`{"unfinished":`)
	q.Headers.Set("Content-Length", strconv.Itoa(len(q.Body)))
	if d := e.Evaluate(q, now); d.Code == 0 || d.Event.Outcome != "requested" {
		t.Fatalf("invalid JSON: %+v", d)
	}
	q.Path = "/observe"
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Outcome != "observe" {
		t.Fatalf("observe: %+v", d)
	}
	q.Path = "/ignore"
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Outcome != "" {
		t.Fatalf("off: %+v", d)
	}
	q = sample()
	q.Method = "TRACE"
	if d := e.Evaluate(q, now); d.Code != 403 || d.Event.Score < 5 || !strings.Contains(d.Event.RuleIDs, "911100") {
		t.Fatalf("CRS method policy: %+v", d)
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
	line, err := command(sock, "check 1 ip=192.0.2.1&site=a.example.org&method=GET&uri=/closed&path=/closed\tHost=a.example.org", time.Second)
	if err != nil || !strings.HasPrefix(line, "403 ") {
		t.Fatal(line, err)
	}
	_, _ = command(sock, "ack "+strings.Fields(line)[1]+" 403", time.Second)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r, err := s.Report("", 1)
	if err != nil || r.Blocked != 1 {
		t.Fatal(r, err)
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
