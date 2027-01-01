package edgewaf

import (
	"net/http"
	"net/netip"
	"strings"
	"time"

	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/wafdetect"
)

type Preview struct {
	Samples    int `json:"samples"`
	Matches    int `json:"matches"`
	WouldDeny  int `json:"wouldDeny"`
	Successful int `json:"successful"`
}

// 只在隔离实例重放日志可见字段，不发送网络请求，不写封禁、事件或在线限流状态。
func (m *Manager) Preview(c Config, entries []logmap.Entry) (Preview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var result Preview
	e, err := Compile(m.dir, c)
	if err != nil {
		return result, err
	}
	defer e.Close()
	for _, v := range entries {
		path := wafdetect.LogPath(v.Path)
		q := Request{Site: strings.ToLower(v.Site), IP: v.IP, Method: v.Method, Path: path, URI: v.Path, Protocol: "HTTP/1.1", Headers: http.Header{"Host": {v.Site}}}
		// 日志中的缺失字段不是空请求头；避免把合成的空头误报为协议异常。
		if v.UA != "" && v.UA != "-" {
			q.Headers.Set("User-Agent", v.UA)
		}
		if v.Referer != "" && v.Referer != "-" {
			q.Headers.Set("Referer", v.Referer)
		}
		d := e.Evaluate(q, v.Time)
		if d.Event.Outcome == "" {
			continue
		}
		result.Samples++
		if d.Event.Reason != "" {
			result.Matches++
		}
		if d.Code != 0 {
			result.WouldDeny++
			if v.Status >= 200 && v.Status < 300 {
				result.Successful++
			}
		}
	}
	return result, nil
}

// Simulate 仅判定用户提交的合成请求。禁止从记录读取正文、回源或写事件，不返回原始值和挑战凭据。
type Simulation struct {
	Config  Config              `json:"config"`
	Site    string              `json:"site"`
	IP      string              `json:"ip"`
	Method  string              `json:"method"`
	URI     string              `json:"uri"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

func (m *Manager) Simulate(input Simulation) (Event, error) {
	if !siteOK.MatchString(input.Site) || !methodOK.MatchString(input.Method) || !strings.HasPrefix(input.URI, "/") || len(input.URI) > 16384 || len(input.Headers) > 512 || len(input.Body) > 256<<10 {
		return Event{}, ErrInvalid
	}
	if _, err := netip.ParseAddr(input.IP); err != nil {
		return Event{}, ErrInvalid
	}
	e, err := Compile(m.dir, input.Config)
	if err != nil {
		return Event{}, err
	}
	defer e.Close()
	q := Request{Site: strings.ToLower(input.Site), IP: input.IP, Method: input.Method, URI: input.URI, Path: wafdetect.LogPath(input.URI), Headers: http.Header{}, Body: []byte(input.Body)}
	for k, values := range input.Headers {
		for _, v := range values {
			q.Headers.Add(k, v)
		}
	}
	d := e.Evaluate(q, time.Now())
	ev := d.Event
	if ev.Outcome == "requested" {
		ev.Outcome = "wouldDeny"
	} else if ev.Outcome == "" {
		ev.Outcome = "off"
	}
	return ev, nil
}
