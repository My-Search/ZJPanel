package edgewaf

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"zjpanel/backend/internal/wafdetect"
)

const (
	maxReplayBody    = 16 << 20
	maxReplaySamples = 200
)

// 仅在本次调用的隔离引擎中按相对时间判定；不取线上流量、不回源、不保存样本。
type ReplayInput struct {
	Config  Config        `json:"config"`
	Samples ReplaySamples `json:"samples"`
}

type ReplaySamples []ReplaySample

// 在解码过程中限制样本数量，避免大量小对象在判定前就撑大结构体切片。
func (samples *ReplaySamples) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return ErrInvalid
	}
	var batch ReplaySamples
	for dec.More() {
		var sample *ReplaySample
		if len(batch) >= maxReplaySamples || dec.Decode(&sample) != nil || sample == nil {
			return ErrInvalid
		}
		batch = append(batch, *sample)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim(']') {
		return ErrInvalid
	}
	*samples = batch
	return nil
}

type ReplaySample struct {
	Site       string      `json:"site"`
	IP         string      `json:"ip"`
	Peer       string      `json:"peer,omitempty"`
	Method     string      `json:"method"`
	URI        string      `json:"uri"`
	Path       string      `json:"path,omitempty"`
	Protocol   string      `json:"protocol,omitempty"`
	Scheme     string      `json:"scheme,omitempty"`
	Headers    http.Header `json:"headers,omitempty"`
	Body       string      `json:"body,omitempty"`
	BodyBase64 string      `json:"bodyBase64,omitempty"`
	OffsetMS   int64       `json:"offsetMS,omitempty"`
	Expect     string      `json:"expect,omitempty"`
}

type ReplayResult struct {
	Rows          []ReplayRow `json:"rows"`
	WouldDeny     int         `json:"wouldDeny"`
	Allowed       int         `json:"allowed"`
	Off           int         `json:"off"`
	Inspected     int         `json:"inspected"`
	Partial       int         `json:"partial"`
	Labeled       int         `json:"labeled"`
	FalsePositive int         `json:"falsePositive"`
	FalseNegative int         `json:"falseNegative"`
	ElapsedUS     int64       `json:"elapsedUS"`
}

type ReplayRow struct {
	Index     int      `json:"index"`
	Profile   string   `json:"profile"`
	Status    int      `json:"status"`
	Action    string   `json:"action"`
	Reason    string   `json:"reason"`
	RuleIDs   string   `json:"ruleIds"`
	Custom    string   `json:"custom"`
	Risk      int      `json:"risk"`
	Bot       string   `json:"bot"`
	Signals   []string `json:"signals,omitempty"`
	LatencyUS int64    `json:"latencyUS"`
	Partial   bool     `json:"partial"`
	Inspected bool     `json:"inspected"`
	Expect    string   `json:"expect"`
}

func (s ReplaySample) request() (Request, error) {
	ip, err := netip.ParseAddr(s.IP)
	if err != nil || !siteOK.MatchString(s.Site) || !methodOK.MatchString(s.Method) || !strings.HasPrefix(s.URI, "/") || len(s.URI) > 16384 || len(s.Headers) > 512 {
		return Request{}, ErrInvalid
	}
	if s.Body != "" && s.BodyBase64 != "" || len(s.Body) > maxReplayBody || len(s.BodyBase64) > base64.StdEncoding.EncodedLen(maxReplayBody) {
		return Request{}, ErrInvalid
	}
	if s.Peer != "" {
		if _, err := netip.ParseAddr(s.Peer); err != nil {
			return Request{}, ErrInvalid
		}
	}
	if s.Protocol == "" {
		s.Protocol = "HTTP/1.1"
	}
	if s.Scheme == "" {
		s.Scheme = "http"
	}
	if s.Protocol != "HTTP/1.1" && s.Protocol != "HTTP/2.0" || s.Scheme != "http" && s.Scheme != "https" || s.Expect != "" && s.Expect != "allow" && s.Expect != "deny" {
		return Request{}, ErrInvalid
	}
	if s.Path == "" {
		s.Path = wafdetect.LogPath(s.URI)
	} else if !strings.HasPrefix(s.Path, "/") || len(s.Path) > 16384 {
		return Request{}, ErrInvalid
	}
	q := Request{Site: strings.ToLower(s.Site), IP: ip.String(), Peer: s.Peer, Method: s.Method, URI: s.URI, Path: s.Path, Protocol: s.Protocol, Scheme: s.Scheme, Headers: http.Header{}}
	count, size := 0, 0
	for k, values := range s.Headers {
		for _, v := range values {
			count++
			size += len(k) + len(v)
			if count > 512 || size > 256<<10 {
				return Request{}, ErrInvalid
			}
			q.Headers.Add(k, v)
		}
	}
	if q.Headers.Get("Host") == "" {
		q.Headers.Set("Host", s.Site)
	}
	if s.BodyBase64 != "" {
		q.Body, err = base64.StdEncoding.Strict().DecodeString(s.BodyBase64)
		if err != nil {
			return Request{}, ErrInvalid
		}
	} else {
		q.Body = []byte(s.Body)
	}
	return q, nil
}

func (m *Manager) Replay(ctx context.Context, input ReplayInput) (ReplayResult, error) {
	var result ReplayResult
	if len(input.Samples) == 0 || len(input.Samples) > maxReplaySamples {
		return result, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	e, err := Compile(m.dir, input.Config)
	if err != nil {
		return result, err
	}
	defer e.Close()
	if err := checkPacks(m.db, input.Config.Packs, false); err != nil {
		return result, err
	}
	start := time.Now()
	result.Rows = make([]ReplayRow, 0, len(input.Samples))
	var last int64
	var total int
	for i, s := range input.Samples {
		if err := ctx.Err(); err != nil {
			return ReplayResult{}, err
		}
		if s.OffsetMS < last || s.OffsetMS > (24*time.Hour).Milliseconds() {
			return ReplayResult{}, ErrInvalid
		}
		last = s.OffsetMS
		q, err := s.request()
		total += len(q.Body)
		if err != nil || total > maxReplayBody {
			return ReplayResult{}, ErrInvalid
		}
		d := e.Evaluate(q, start.Add(time.Duration(last)*time.Millisecond))
		ev := d.Event
		row := ReplayRow{
			Index: i + 1, Profile: ev.Profile, Status: d.Code, Action: ev.Action, Reason: ev.Reason,
			RuleIDs: ev.RuleIDs, Custom: ev.CustomLabel(), Risk: ev.Risk, Bot: ev.Bot, Signals: ev.Signals,
			LatencyUS: ev.LatencyUS, Partial: ev.Partial, Inspected: d.BodyInspected, Expect: s.Expect,
		}
		switch {
		case ev.Outcome == "":
			result.Off++
			row.Action = "off"
		case d.Code != 0:
			result.WouldDeny++
		default:
			result.Allowed++
			if row.Action == "" {
				row.Action = "allow"
			}
		}
		if ev.Partial {
			result.Partial++
		} else if d.BodyInspected {
			result.Inspected++
		}
		if s.Expect != "" {
			result.Labeled++
		}
		if s.Expect == "allow" && d.Code != 0 {
			result.FalsePositive++
		}
		if s.Expect == "deny" && d.Code == 0 {
			result.FalseNegative++
		}
		result.Rows = append(result.Rows, row)
	}
	result.ElapsedUS = time.Since(start).Microseconds()
	return result, nil
}
