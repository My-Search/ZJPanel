package edgewaf

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/wafdetect"
)

func TestSafeGlobalDefaultsAndSiteInheritance(t *testing.T) {
	presets := Defaults().Profiles["off"].RuleModes
	blockCount := 0
	for _, mode := range presets {
		if mode == "block" {
			blockCount++
		}
	}
	if blockCount != 7 || presets[RuleDangerousMethod] != "observe" || presets[wafdetect.RFI] != "observe" || presets[wafdetect.XXE] != "observe" {
		t.Fatalf("unexpected default rule presets: %+v", presets)
	}
	legacy := Config{Profiles: map[string]Profile{"p": {RuleModes: map[int]string{RuleSQLi: "block", RuleDangerousMethod: "block", wafdetect.RFI: "block"}}}}
	if changed, _ := normalizeLegacyPolicy(&legacy); !changed || legacy.Profiles["p"].RuleModes[RuleSQLi] != "block" || legacy.Profiles["p"].RuleModes[RuleDangerousMethod] != "observe" || legacy.Profiles["p"].RuleModes[wafdetect.RFI] != "observe" {
		t.Fatalf("legacy broad defaults not downgraded safely: %+v", legacy.Profiles["p"].RuleModes)
	}
	c := Defaults()
	global := c.Profiles[c.Default]
	global.Mode = "block"
	global.BodyKB = 1
	c.Profiles[c.Default] = global
	c.Sites["custom.example.org"] = "custom"
	custom := global
	custom.RuleModes = map[int]string{RuleSQLi: "observe"}
	custom.BodyLimitMode = "block"
	c.Profiles["custom"] = custom

	e := checkedEngine(t, c)
	strong := sample()
	strong.URI += "?id=1%27+OR+1%3D1--"
	if d := e.Evaluate(strong, time.Now()); d.Code != 403 || d.Event.Rule != RuleSQLi {
		t.Fatalf("inherited global precise detection must block: %+v", d)
	}
	customReq := strong
	customReq.Site = "custom.example.org"
	if d := e.Evaluate(customReq, time.Now()); d.Code != 0 || d.Event.Outcome != "observe" {
		t.Fatalf("site override should observe SQLi: %+v", d)
	}

	weak := sample()
	weak.URI += "?q=sleep(1)"
	if d := e.Evaluate(weak, time.Now()); d.Code != 0 {
		t.Fatalf("weak signal must never block: %+v", d)
	}

	large := sample()
	large.Method = "POST"
	large.Headers.Set("Content-Type", "application/json")
	large.Body = []byte(`{"text":"` + strings.Repeat("a", 2048) + `"}`)
	large.Site = "inherit.example.org"
	if d := e.Evaluate(large, time.Now()); d.Code != 0 {
		t.Fatalf("body limit must not reject by default: %+v", d)
	}
	large.Site = "custom.example.org"
	if d := e.Evaluate(large, time.Now()); d.Code != 413 {
		t.Fatalf("explicit site body limit block expected 413: %+v", d)
	}

	global.BodyLimitMode = "observe"
	global.RuleModes = defaultRuleModes()
	c.Sites["observe-limit.example.org"] = "observe-limit"
	c.Profiles["observe-limit"] = global
	observeEngine := checkedEngine(t, c)
	large.Site = "observe-limit.example.org"
	if d := observeEngine.Evaluate(large, time.Now()); d.Code != 0 || d.Event.Outcome != "observe" || d.Event.Reason != "incomplete" {
		t.Fatalf("bodyLimitMode observe expected observe event: %+v", d)
	}
}

func TestBodyAndTimeoutModesValidationAndTimeoutEvidence(t *testing.T) {
	c := policy()
	p := c.Profiles["live"]
	for _, mode := range []string{"off", "observe", "block", ""} {
		p.BodyLimitMode, p.TimeoutMode = mode, mode
		c.Profiles["live"] = p
		if err := c.validate(); err != nil {
			t.Fatalf("valid disposition mode %q rejected: %v", mode, err)
		}
	}
	p.BodyLimitMode = "deny"
	c.Profiles["live"] = p
	if c.validate() == nil {
		t.Fatal("invalid bodyLimitMode accepted")
	}
	p.BodyLimitMode, p.TimeoutMode = "off", "sometimes"
	c.Profiles["live"] = p
	if c.validate() == nil {
		t.Fatal("invalid timeoutMode accepted")
	}
	p.TimeoutMode = "block"
	p.RuleModes = map[int]string{RuleSQLi: "block", wafdetect.Protocol: "observe"}
	c.Profiles["live"] = p
	if err := c.validate(); err != nil {
		t.Fatalf("explicit block rule mode rejected: %v", err)
	}

	mkEngine := func(mode string) *Engine {
		cc := policy()
		pp := cc.Profiles["live"]
		// 证据在查询串（先于请求头正文处理命中），海量请求头让完整检测在任何机器上都远超 10ms 预算。
		// 此前把填充塞进查询串配 30ms，在较快的 CI runner 上会被完整跑完，block 用例就拿到普通 403 而不是 503。
		pp.BudgetMS, pp.TimeoutMode = 10, mode
		pp.Inspection = "block"
		cc.Profiles["live"] = pp
		return checkedEngine(t, cc)
	}
	q := sample()
	q.URI = "/products?id=1%27+OR+1%3D1--"
	filler := strings.Repeat("a", 8000)
	for i := 0; i < 1900; i++ {
		q.Headers.Set(fmt.Sprintf("X-Fill-%d", i), filler)
	}
	for _, tc := range []struct {
		mode string
		want int
	}{{"off", 403}, {"observe", 403}, {"block", 503}} {
		d := mkEngine(tc.mode).Evaluate(q, time.Now())
		if d.Code != tc.want {
			t.Fatalf("timeoutMode=%s with prior exact evidence: got %d want %d (%+v)", tc.mode, d.Code, tc.want, d.Event)
		}
	}

	z := zones{}
	if got := z.policy(Profile{Mode: "block", BodyKB: 1024, TimeoutMode: "off"}, 0); got != "open:1048576" {
		t.Fatalf("default timeoutMode off must render open for service timeout: %s", got)
	}
	if got := z.policy(Profile{Mode: "block", BodyKB: 1024, TimeoutMode: "block"}, 0); got != "block:1048576" {
		t.Fatalf("explicit timeoutMode block must render block: %s", got)
	}
}
