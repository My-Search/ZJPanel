package browser

import (
	"fmt"
	"net/url"
	"strings"
)

// targetSpec click/type/hover/scroll/select 的元素目标：ref（snapshot 引用）、
// CSS selector 或视口坐标，三者互斥。ref 只在当前页面快照内有效。
type targetSpec struct {
	Ref      string
	Selector string
	X        float64
	Y        float64
	HasXY    bool
}

func parseTarget(args map[string]any, require bool) (targetSpec, error) {
	var t targetSpec
	t.Ref = strings.TrimSpace(str(args["ref"]))
	t.Selector = strings.TrimSpace(str(args["selector"]))
	if t.Ref != "" && t.Selector != "" {
		return t, fmt.Errorf("ref 与 selector 只能传一个")
	}
	if t.Ref != "" && !refPattern.MatchString(t.Ref) {
		return t, fmt.Errorf("ref 格式无效: %s", t.Ref)
	}
	x, xok := floatOf(args["x"])
	y, yok := floatOf(args["y"])
	if xok != yok {
		return t, fmt.Errorf("x 与 y 需成对出现")
	}
	if xok && yok {
		t.X, t.Y, t.HasXY = x, y, true
	}
	if require && t.Ref == "" && t.Selector == "" && !t.HasXY {
		return t, fmt.Errorf("需要 ref/selector 或 x/y 坐标")
	}
	return t, nil
}

func (t targetSpec) payload() map[string]any {
	m := map[string]any{}
	if t.Ref != "" {
		m["ref"] = t.Ref
	}
	if t.Selector != "" {
		m["selector"] = t.Selector
	}
	if t.HasXY {
		m["x"] = t.X
		m["y"] = t.Y
	}
	return m
}

func floatOf(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		var f float64
		if _, err := fmt.Sscanf(s, "%f", &f); err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func validateNavURL(raw string, allowEmpty bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("缺少 url")
	}
	if isBlankURL(raw) {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("URL 无效: %s", raw)
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return fmt.Errorf("只允许 http/https URL 或 about:blank（file://、javascript: 等一律拒绝）")
	}
	return nil
}

func isBlankURL(raw string) bool {
	return strings.EqualFold(strings.TrimSpace(raw), "about:blank")
}
