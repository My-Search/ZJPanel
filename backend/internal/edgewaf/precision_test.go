package edgewaf

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/wafdetect"
)

// 同一个值应按证据判定，不应因为传输格式或参数名像自由文本就免检。
func TestFieldEvidenceAcrossInputs(t *testing.T) {
	base := checkedEngine(t, policy())
	extended := checkedEngine(t, enhancedPolicy("block"))
	for _, tc := range []struct {
		name, key, value string
		rule             int
		confidence       string
		code             int
	}{
		{"order label", "message", "订单咨询\r\nID - 12345", 0, "", 0},
		{"order number", "message", "物流信息\nID -12345", 0, "", 0},
		{"help article", "content", "官方文档中的步骤：\r\ncurl https://example.org/help", RuleRCE, "low", 0},
		{"path search", "q", "/etc/hosts", RuleLFI, "low", 0},
		{"path reference", "content", "配置文件：/etc/hosts", RuleLFI, "low", 0},
		{"file argument", "file", "/etc/hosts", RuleLFI, "medium", 403},
		{"file traversal", "content", "../../etc/passwd", RuleLFI, "high", 403},
		{"command chain", "message", ";cat /etc/passwd", RuleRCE, "high", 403},
		{"SQL structure", "content", "1' OR 1=1--", RuleSQLi, "high", 403},
		{"active markup", "q", "<script>alert(1)</script>", RuleXSS, "high", 403},
		{"article embed", "content", `<p>产品视频</p><iframe src="https://media.example.org/embed/12"></iframe>`, RuleXSS, "low", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := url.Values{tc.key: {tc.value}}.Encode()
			body, err := json.Marshal(map[string]string{tc.key: tc.value})
			if err != nil {
				t.Fatal(err)
			}
			for _, input := range []struct {
				engine *Engine
				loc    string
			}{{base, "query"}, {base, "form"}, {extended, "query"}, {extended, "form"}, {extended, "json"}} {
				q := sample()
				switch input.loc {
				case "query":
					q.URI += "?" + params
				case "form":
					q.Method, q.Body = "POST", []byte(params)
					q.Headers.Set("Content-Type", "application/x-www-form-urlencoded")
				case "json":
					q.Method, q.Body = "POST", body
					q.Headers.Set("Content-Type", "application/json")
				}
				d := input.engine.Evaluate(q, time.Now())
				ev := d.Event
				if d.Code != tc.code || ev.Rule != tc.rule || ev.Confidence != tc.confidence || ev.Partial || !ev.BanUntil.IsZero() {
					t.Fatalf("%s: code=%d rule=%d confidence=%s reason=%s", input.loc, d.Code, ev.Rule, ev.Confidence, ev.Reason)
				}
				if tc.rule != 0 && (ev.Location != input.loc || ev.Param != tc.key || tc.code == 0 && ev.Outcome != "observe") {
					t.Fatal("wrong evidence or disposition", ev)
				}
			}
		})
	}
}

func TestExtendedContextBoundaries(t *testing.T) {
	e := checkedEngine(t, enhancedPolicy("block"))
	const js, xml = "application/json", "application/xml"
	for _, tc := range []struct {
		name, media, body string
		rule, code        int
		partial           bool
	}{
		{"analytics", js, `{"page":"https://shop.example.org/index.php","title":"门店首页"}`, wafdetect.RFI, 0, false},
		{"analytics form", "application/x-www-form-urlencoded", `page=https%3A%2F%2Fshop.example.org%2Findex.php`, wafdetect.RFI, 0, false},
		{"nested analytics", js, `{"events":[{"page":"https://shop.example.org/index.php"}]}`, wafdetect.RFI, 0, false},
		{"remote file", js, `{"file":"https://files.invalid/t.php"}`, wafdetect.RFI, 403, false},
		{"same category", js, `{"page":"https://shop.example.org/index.php","file":"https://files.invalid/t.php"}`, wafdetect.RFI, 403, false},
		{"doctype name", xml, `<!DOCTYPE identity><identity/>`, 0, 0, false},
		{"element names", xml, `<!DOCTYPE system [<!ELEMENT system EMPTY>]><system/>`, 0, 0, false},
		{"declared entity", xml, `<!DOCTYPE doc [<!ENTITY sample 'text'>]><doc/>`, wafdetect.XXE, 403, true},
		{"scan after doctype", xml, `<!DOCTYPE identity><identity><q>1' OR 1=1--</q></identity>`, RuleSQLi, 403, false},
		{"strong after weak", js, `{"q":"/etc/hosts","q":"../../etc/passwd"}`, RuleLFI, 403, false},
		{"strong after direct path", js, `{"file":"/etc/hosts","file":"../../etc/passwd"}`, RuleLFI, 403, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sample()
			q.Method, q.Body = "POST", []byte(tc.body)
			q.Headers.Set("Content-Type", tc.media)
			d := e.Evaluate(q, time.Now())
			if d.Code != tc.code || d.Event.Rule != tc.rule || d.Event.Partial != tc.partial || d.BodyInspected == tc.partial {
				t.Fatalf("code=%d inspected=%t event=%+v", d.Code, d.BodyInspected, d.Event)
			}
			if tc.code == 403 && d.Event.Confidence != "high" || tc.code == 0 && tc.rule != 0 && d.Event.Outcome != "observe" {
				t.Fatal("wrong primary evidence", d.Event)
			}
		})
	}
}

func TestBusinessDataWithinBodyBudget(t *testing.T) {
	e := checkedEngine(t, enhancedPolicy("block"))
	for _, body := range []string{
		`{"article":"` + strings.Repeat("文", 24<<10) + `"}`,
		`{"values":[` + strings.Repeat("12,", 2100) + `13]}`,
	} {
		q := sample()
		q.Method = "POST"
		q.Headers.Set("Content-Type", "application/json")
		q.Body = []byte(body)
		if d := e.Evaluate(q, time.Now()); d.Code != 0 || d.Event.Partial || !d.BodyInspected {
			t.Errorf("%d bytes: valid business data was not fully inspected: %+v", len(body), d.Event)
		}
		q.Body = []byte(strings.TrimSuffix(body, "}") + `,"q":"1' OR 1=1--"}`)
		if d := e.Evaluate(q, time.Now()); d.Code != 403 || d.Event.Rule != RuleSQLi || d.Event.Partial {
			t.Fatal("large business fields obscured the next field", d.Event)
		}
	}
}

func TestResourceLimitsRemainBounded(t *testing.T) {
	c := enhancedPolicy("block")
	p := c.Profiles["live"]
	p.BodyKB = 2048
	c.Profiles["live"] = p
	e := checkedEngine(t, c)
	strictC := enhancedPolicy("block")
	strictP := strictC.Profiles["live"]
	strictP.BodyKB, strictP.TimeoutMode = 2048, "block"
	strictC.Profiles["live"] = strictP
	strict := checkedEngine(t, strictC)
	for _, body := range []string{
		`{"article":"` + strings.Repeat("a", maxFieldBytes+1) + `"}`,
		`[` + strings.Repeat("1,", maxFields*fieldUnits) + `2]`,
		`[` + strings.Repeat(`"a",`, maxFields) + `"b"]`,
	} {
		q := sample()
		q.Method, q.Body = "POST", []byte(body)
		q.Headers.Set("Content-Type", "application/json")
		if d := e.Evaluate(q, time.Now()); d.Code != 0 || !d.Event.Partial || d.BodyInspected || d.Event.Reason != "" {
			t.Fatal("default resource budget must not reject", d.Event)
		}
		d := strict.Evaluate(q, time.Now())
		if d.Code != 403 || !d.Event.Partial || d.BodyInspected || d.Event.Reason != "complexity" || d.Event.Confidence != "policy" {
			t.Fatal("explicit resource block policy missing or recorded as attack", d.Event)
		}
	}
}
