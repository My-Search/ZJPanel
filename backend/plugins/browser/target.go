package browser

import (
	"fmt"
	"net/url"
	"strings"

	"zjpanel/backend/internal/i18n"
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
		return t, i18n.E("plugin.browser.error.ref_selector_conflict", nil)
	}
	if t.Ref != "" && !refPattern.MatchString(t.Ref) {
		return t, i18n.E("plugin.browser.error.invalid_ref", map[string]any{"ref": t.Ref})
	}
	x, xok := floatOf(args["x"])
	y, yok := floatOf(args["y"])
	if xok != yok {
		return t, i18n.E("plugin.browser.error.coord_pair", nil)
	}
	if xok && yok {
		t.X, t.Y, t.HasXY = x, y, true
	}
	if require && t.Ref == "" && t.Selector == "" && !t.HasXY {
		return t, i18n.E("plugin.browser.error.target_required", nil)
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
		return i18n.E("plugin.browser.error.url_required", nil)
	}
	if isBlankURL(raw) {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return i18n.E("plugin.browser.error.invalid_url", map[string]any{"url": raw})
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return i18n.E("plugin.browser.error.url_scheme", nil)
	}
	return nil
}

func isBlankURL(raw string) bool {
	return strings.EqualFold(strings.TrimSpace(raw), "about:blank")
}
