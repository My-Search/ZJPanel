package edgewaf

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestResponseAuditBoundaries(t *testing.T) {
	p := Profile{ResponseHeaders: true, ResponseKB: 1, ResponseMIME: []string{"text/plain"}}
	if (Profile{}).scanDirective() != "" || p.scanDirective() != "scan true 1024 text/plain" {
		t.Fatal("unexpected audit directive")
	}
	compress := func(body string) []byte {
		t.Helper()
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	const diagnostic = "SQLSTATE[12345]"
	for _, tc := range []struct {
		name    string
		sample  responseSample
		partial bool
		signals []string
	}{
		{"unselected MIME", responseSample{media: "image/png", body: []byte(diagnostic)}, false, nil},
		{"compressed", responseSample{media: "text/plain", encoding: "gzip", body: compress(diagnostic)}, false, []string{"database_error"}},
		{"unsupported encoding", responseSample{media: "text/plain", encoding: "br", body: []byte(diagnostic)}, true, nil},
		{"expansion limit", responseSample{media: "text/plain", encoding: "gzip", body: compress(strings.Repeat("a", 1025))}, true, nil},
		{"truncated", responseSample{media: "text/plain", body: []byte(diagnostic), partial: true}, true, []string{"database_error"}},
		{"flag allowlist", responseSample{flags: []string{"cookie_secure", "cookie_secure", "raw-fixture"}}, false, []string{"cookie_secure"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ev Event
			tc.sample.inspect(p, &ev)
			if !slices.Equal(ev.Signals, tc.signals) || ev.Partial != tc.partial || (ev.Outcome == "observe") != (len(tc.signals) > 0) {
				t.Fatal("incorrect audit outcome")
			}
			data, err := json.Marshal(ev)
			if err != nil || bytes.Contains(data, []byte(diagnostic)) || bytes.Contains(data, []byte("raw-fixture")) {
				t.Fatal("raw data in response event")
			}
		})
	}
}

func TestResponseExpandedSignals(t *testing.T) {
	var ev Event
	responseSample{flags: []string{"csp_unsafe_inline", "clickjacking", "hsts_max_age", "cors_credentials", "raw-fixture"}}.inspect(Profile{ResponseHeaders: true}, &ev)
	if !slices.Equal(ev.Signals, []string{"csp_unsafe_inline", "clickjacking", "hsts_max_age", "cors_credentials"}) || ev.Reason != "response" {
		t.Fatal(ev)
	}
	p := Profile{ResponseKB: 2, ResponseMIME: []string{"text/plain"}}
	for want, body := range map[string]string{
		"private_key":      "-----BEGIN RSA PRIVATE KEY-----",
		"credential":       `{"api_key":"abcdefghijklmnop"}`,
		"cloud_access_key": "AKIAIOSFODNN7EXAMPLE",
		"jwt":              "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signaturepart12",
		"credential_uri":   "mysql://root:s3cret@db.internal/app",
		"database_error":   "SQLSTATE[42000]",
		"stack_trace":      "Traceback (most recent call last):",
	} {
		var event Event
		responseSample{media: "text/plain", body: []byte(body)}.inspect(p, &event)
		if !slices.Contains(event.Signals, want) || event.Severity != "high" {
			t.Fatalf("%s: %v", want, event)
		}
	}
	normal := `{"message":"order 42 ok","url":"https://example.org/docs","token_count":3,"version":"1.2.3"}`
	var clean Event
	responseSample{media: "text/plain", body: []byte(normal)}.inspect(p, &clean)
	if len(clean.Signals) != 0 || clean.Reason != "" {
		t.Fatalf("normal business response flagged: %v", clean)
	}
}

func TestResponseReceiptDoesNotCountAsRequest(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	w := worker{stream: newStream(store)}
	c := policy()
	p := c.Profiles["live"]
	p.ResponseKB, p.ResponseHeaders = 1, true
	c.Profiles["live"] = p
	e := checkedEngine(t, c)
	const body = "SQLSTATE[12345]"
	v := url.Values{"site": {"a.example.org"}, "ip": {"192.0.2.4"}, "method": {"GET"}, "path": {"/diagnostic"}, "mime": {"text/plain"}, "size": {strconv.Itoa(len(body))}, "status": {"200"}, "rid": {"sample"}, "partial": {"1"}}
	if err := w.response(e, 3, v.Encode(), strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if len(w.stream.queue) != 1 || w.reserved.Load() != 0 || w.metrics.responses.Load() != 1 || w.metrics.truncated.Load() != 1 {
		t.Fatal("unexpected response counters or reservation leak")
	}
	ev := <-w.stream.queue
	if ev.RequestID != "sample" || ev.Phase != "response" || ev.Status != 200 || ev.Revision != 3 || ev.Outcome != "observe" {
		t.Fatal("missing response metadata")
	}
	if err := w.stream.flush([]Event{ev}, []receipt{{ev.ID, 403}}); err != nil {
		t.Fatal(err)
	}
	r, err := store.Report(ev.Site, 1)
	if err != nil || r.Checks != 0 || r.Matches != 1 || r.Blocked != 0 || r.Unconfirmed != 0 {
		t.Fatal("audit counted as request or block", err)
	}
	v.Set("size", "1025")
	if err := w.response(e, 3, v.Encode(), strings.NewReader(body)); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted oversize sample")
	}
	v.Set("size", "12")
	if err := w.response(e, 3, v.Encode(), strings.NewReader("short")); err == nil || w.reserved.Load() != 0 || len(w.stream.queue) != 0 {
		t.Fatal("short read must release memory without writing events")
	}
}
