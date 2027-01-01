package edgewaf

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type trafficSample struct {
	Name     string `json:"name"`
	Method   string `json:"method"`
	Media    string `json:"media"`
	URI      string `json:"uri"`
	Body     string `json:"body"`
	Rule     int    `json:"rule"`
	Enhanced string `json:"enhanced"`
}

// 版本化的正常业务/攻击样本库：修改检测规则必须同时通过误报与覆盖回归。
// 「enhanced: observe」用于明确需要引用攻击示例的自由文本业务（如聊天、文章），
// 这类字段应验证观察模式只记录不拒绝；增强拦截模式不建议直接套在自由文本接口上。
func TestTrafficSampleLibrary(t *testing.T) {
	data, err := os.ReadFile("testdata/traffic_samples.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Normal  []trafficSample `json:"normal"`
		Attacks []trafficSample `json:"attacks"`
	}
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Normal) < 24 || len(corpus.Attacks) < 16 {
		t.Fatalf("sample library unexpectedly small: %d/%d", len(corpus.Normal), len(corpus.Attacks))
	}
	normal := checkedEngine(t, policy())
	observe := checkedEngine(t, enhancedPolicy("observe"))
	block := checkedEngine(t, enhancedPolicy("block"))
	now := time.Now()
	observed := 0
	for _, item := range corpus.Normal {
		q := requestFromSample(item)
		if d := normal.Evaluate(q, now); d.Code != 0 {
			t.Errorf("normal sample %q rejected by default policy: %+v", item.Name, d)
		}
		o := observe.Evaluate(q, now)
		if o.Code != 0 {
			t.Errorf("normal sample %q rejected in observe mode: %+v", item.Name, o)
		}
		if item.Enhanced == "observe" {
			observed++
			if o.Event.RuleIDs == "" && o.Event.Reason == "" {
				t.Errorf("normal sample %q should be observed with an attack signal: %+v", item.Name, o)
			}
			if item.Rule != 0 && !strings.Contains(o.Event.RuleIDs, strconv.Itoa(item.Rule)) && o.Event.Rule != item.Rule {
				t.Errorf("normal sample %q observed unexpected rule: %s", item.Name, o.Event.RuleIDs)
			}
			continue
		}
		if d := block.Evaluate(q, now); d.Code != 0 {
			t.Errorf("normal sample %q rejected in enhanced block mode: %+v", item.Name, d)
		}
	}
	if observed == 0 {
		t.Fatal("sample library must keep at least one observe-only free-text case")
	}
	for _, item := range corpus.Attacks {
		q := requestFromSample(item)
		d := block.Evaluate(q, now)
		if d.Code == 0 && d.Event.Reason == "" {
			t.Errorf("attack sample %q missed", item.Name)
			continue
		}
		if item.Rule != 0 && !strings.Contains(d.Event.RuleIDs, strconv.Itoa(item.Rule)) && d.Event.Rule != item.Rule {
			t.Errorf("attack sample %q matched unexpected rule: %s", item.Name, d.Event.RuleIDs)
		}
	}
}

func requestFromSample(item trafficSample) Request {
	q := sample()
	q.Method = item.Method
	q.URI = item.URI
	q.Path = item.URI
	if i := strings.IndexByte(item.URI, '?'); i >= 0 {
		q.Path = item.URI[:i]
	}
	if item.Media != "" {
		q.Headers.Set("Content-Type", item.Media)
		q.Body = []byte(item.Body)
	}
	return q
}
