package edgewaf

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 只异步审计上游响应；不缓存整页、不延迟回源、不把响应值写入事件。
var responseFindings = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"private_key", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)},
	{"credential", regexp.MustCompile(`(?i)(?:["'](?:password|passwd|api[_-]?key|access[_-]?token|client[_-]?secret)["']\s*:\s*["'][^"'\s*]{8,}|\bAuthorization:\s*Bearer\s+[a-z0-9_.-]{16,})`)},
	{"cloud_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b|\bLTAI[0-9A-Za-z]{12,20}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
	{"credential_uri", regexp.MustCompile(`(?i)\b(?:mysql|postgres(?:ql)?|mongodb(?:\+srv)?|redis|amqp)://[^:@/\s"']+:[^@/\s"']+@`)},
	{"database_error", regexp.MustCompile(`(?i)(?:SQLSTATE\[[0-9A-Z]{5}\]|you have an error in your SQL syntax|org\.postgresql\.util\.PSQLException|ORA-[0-9]{5}:|sqlite3\.OperationalError:)`)},
	{"stack_trace", regexp.MustCompile(`(?im)(?:Traceback \(most recent call last\):|^\s*at [\w$.]+\([^()\r\n]+\.java:\d+\)|^goroutine \d+ \[running\]:|Fatal error:.{1,160} on line \d+|^\s*#0 .{1,160}\.php\(\d+\))`)},
}
var headerFindings = []string{"server_version", "powered_by", "cookie_secure", "cookie_http_only", "cookie_same_site", "csp", "csp_unsafe_inline", "clickjacking", "hsts", "hsts_max_age", "cors_credentials", "nosniff"}
var defaultMIME = []string{"text/html", "text/plain", "application/json", "application/xml", "text/xml", "application/problem+json"}

func (p Profile) responseTypes() []string {
	if len(p.ResponseMIME) > 0 {
		return p.ResponseMIME
	}
	return defaultMIME
}
func (p Profile) scanDirective() string {
	if !p.ResponseHeaders && p.ResponseKB == 0 {
		return ""
	}
	return fmt.Sprintf("scan %t %d %s", p.ResponseHeaders, p.ResponseKB*1024, strings.Join(p.responseTypes(), ","))
}

type responseSample struct {
	media, encoding string
	body            []byte
	flags           []string
	partial         bool
}

func (s responseSample) inspect(p Profile, ev *Event) {
	start := time.Now()
	if p.ResponseHeaders {
		for _, flag := range headerFindings {
			if slices.Contains(s.flags, flag) {
				ev.Signals = append(ev.Signals, flag)
			}
		}
	}
	ev.Severity = "low"
	if p.ResponseKB > 0 && slices.Contains(p.responseTypes(), s.media) {
		ev.Partial = s.partial
		data, reason := decodedBody(Request{Headers: http.Header{"Content-Encoding": {s.encoding}}, Body: s.body}, p.ResponseKB*1024)
		if reason != "" {
			ev.Partial = true
		}
		for _, finding := range responseFindings {
			if finding.pattern.Match(data) {
				ev.Signals = append(ev.Signals, finding.name)
				ev.Severity = "high"
			}
		}
	}
	ev.LatencyUS = time.Since(start).Microseconds()
	if len(ev.Signals) == 0 {
		return
	}
	ev.Reason = "response"
	ev.RuleIDs = strings.Join(ev.Signals, ",")
	ev.Action, ev.Outcome, ev.Confidence = "log", "observe", "policy"
}

func (w *worker) response(e *Engine, rev uint, meta string, r io.Reader) error {
	v, err := url.ParseQuery(meta)
	if err != nil {
		return err
	}
	site, path, method := strings.ToLower(v.Get("site")), v.Get("path"), v.Get("method")
	ip, err := netip.ParseAddr(v.Get("ip"))
	if err != nil || site == "" || path == "" || method == "" {
		return ErrInvalid
	}
	name, _ := e.config.resolve(site, path, method)
	p := e.config.Profiles[name]
	size, err := strconv.Atoi(v.Get("size"))
	if err != nil || p.Mode == "off" || size < 0 || size > p.ResponseKB*1024 {
		return ErrInvalid
	}
	sample := responseSample{media: v.Get("mime"), encoding: v.Get("encoding"), flags: strings.Split(v.Get("flags"), ","), partial: v.Get("partial") == "1"}
	if size > 0 {
		if !slices.Contains(p.responseTypes(), sample.media) {
			return ErrInvalid
		}
		n := int64(size + p.ResponseKB*1024)
		if !w.reserve(n) {
			w.overloads.Add(1)
			return ErrOffline
		}
		defer w.reserved.Add(-n)
		sample.body = make([]byte, size)
		if _, err := io.ReadFull(r, sample.body); err != nil {
			return err
		}
	}
	status, _ := strconv.Atoi(v.Get("status"))
	ev := Event{Time: time.Now(), RequestID: v.Get("rid"), Revision: rev, Site: site, Path: short(path, 512), Method: method, IP: ip.String(), Profile: name, Mode: p.Mode, Status: status, Phase: "response"}
	sample.inspect(p, &ev)
	w.metrics.responses.Add(1)
	if ev.Partial {
		w.metrics.truncated.Add(1)
	}
	if ev.Outcome != "" {
		ev.ID = rand.Text()
		w.enqueue(ev)
	}
	return nil
}
