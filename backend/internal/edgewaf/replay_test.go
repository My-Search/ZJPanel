package edgewaf

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"zjpanel/backend/internal/pkg"
)

func TestReplayIsolationAndRedaction(t *testing.T) {
	m, err := New(&pkg.Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c := enhancedPolicy("block")
	p := c.Profiles["live"]
	p.Rate, p.Burst = 1, 0
	c.Profiles["live"] = p
	c.Packs = []RulePack{{Name: "orders", Version: 3, Rules: []Rule{{Name: "review", Action: "deny", Conditions: []Condition{{"json", "region", "^demo"}}}}}}
	first := ReplaySample{
		Site: "a.example.org", IP: "192.0.2.5", Method: "POST", URI: "/order?key=fixture", Protocol: "HTTP/2.0",
		Headers: http.Header{"Content-Type": {"application/json"}, "Cookie": {"theme=fixture"}}, Body: `{ "region": "demo-fixture" }`, Expect: "deny",
	}
	second := first
	second.Expect, second.OffsetMS = "allow", 10
	third := first
	third.Body, third.BodyBase64, third.OffsetMS = "", base64.StdEncoding.EncodeToString([]byte(`{"region":"other"}`)), 1000
	off := first
	off.Site, off.Expect, off.OffsetMS = "b.example.org", "", 2000
	input := ReplayInput{Config: c, Samples: []ReplaySample{first, second, third, off}}
	for range 2 {
		got, err := m.Replay(t.Context(), input)
		if err != nil || len(got.Rows) != 4 || got.WouldDeny != 2 || got.Allowed != 1 || got.Off != 1 || got.Inspected != 2 || got.Partial != 0 || got.Labeled != 3 || got.FalsePositive != 1 || got.FalseNegative != 1 {
			t.Fatal("incorrect replay totals", err)
		}
		if got.Rows[0].Custom != "orders@3/review" || got.Rows[0].Status != 403 || got.Rows[1].Status != 429 || got.Rows[1].Reason != "rate" || got.Rows[2].Action != "allow" || got.Rows[3].Action != "off" {
			t.Fatal("incorrect ordering, version or isolated rate window")
		}
		data, err := json.Marshal(got)
		if err != nil || strings.Contains(string(data), "fixture") || strings.Contains(string(data), first.IP) || strings.Contains(string(data), third.BodyBase64) {
			t.Fatal("raw sample returned")
		}
	}
	if report, err := m.Report("", 1); err != nil || report.Checks != 0 || report.Matches != 0 {
		t.Fatal("replay changed the live report", err)
	}
	if versions, err := m.PackVersions("orders"); err != nil || len(versions) != 0 {
		t.Fatal("replay published a pack", err)
	}
}

func TestReplayDecodeLimits(t *testing.T) {
	var input ReplayInput
	for _, tc := range []struct {
		n     int
		valid bool
	}{{200, true}, {201, false}} {
		data := `{"samples":[` + strings.Repeat(`{},`, tc.n-1) + `{}]}`
		err := json.Unmarshal([]byte(data), &input)
		if (err == nil) != tc.valid || tc.valid && len(input.Samples) != tc.n {
			t.Fatalf("decode %d samples: got %d, err=%v", tc.n, len(input.Samples), err)
		}
	}
	for _, s := range []string{`null`, `{}`, `[null]`, `[{"unexpected":true}]`} {
		if json.Unmarshal([]byte(`{"samples":`+s+`}`), &input) == nil {
			t.Fatal("invalid samples accepted")
		}
	}
}

func TestReplayRejectsInvalidBatches(t *testing.T) {
	m, err := New(&pkg.Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := ReplaySample{Site: "a.example.org", IP: "192.0.2.1", Method: "GET", URI: "/", OffsetMS: 10}
	input := ReplayInput{Config: policy()}
	invalid := func(samples ...ReplaySample) {
		t.Helper()
		input.Samples = samples
		got, err := m.Replay(t.Context(), input)
		if !errors.Is(err, ErrInvalid) || len(got.Rows) != 0 {
			t.Fatal("invalid batch accepted or partial results leaked", err)
		}
	}
	invalid()
	invalid(make([]ReplaySample, 201)...)
	for _, change := range []func(*ReplaySample){
		func(v *ReplaySample) { v.OffsetMS = 9 },
		func(v *ReplaySample) { v.OffsetMS = 86400001 },
		func(v *ReplaySample) { v.Protocol = "invalid" },
		func(v *ReplaySample) { v.Peer = "invalid" },
		func(v *ReplaySample) { v.Expect = "invalid" },
		func(v *ReplaySample) { v.BodyBase64 = "!" },
		func(v *ReplaySample) { v.Body, v.BodyBase64 = "{}", "e30=" },
		func(v *ReplaySample) { v.Headers = http.Header{"X-Test": make([]string, 513)} },
	} {
		bad := s
		change(&bad)
		invalid(s, bad)
	}
	large := s
	large.Body = strings.Repeat("x", maxReplayBody/2+1)
	invalid(large, large)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	input.Samples = []ReplaySample{s}
	if _, err := m.Replay(ctx, input); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored", err)
	}
}
