package i18n

import (
	"regexp"
	"strings"
	"testing"
)

var placeholderRe = regexp.MustCompile(`\{(\w+)\}`)

func placeholders(s string) map[string]bool {
	out := map[string]bool{}
	for _, m := range placeholderRe.FindAllStringSubmatch(s, -1) {
		out[m[1]] = true
	}
	return out
}

// TestCatalogParity 中文 catalog 的每个 key 必须有英文翻译；英文 overlay 允许
// 只存在于英文侧（plugin.* 是内置插件元数据的覆盖层，中文以代码默认字段为准）。
func TestCatalogParity(t *testing.T) {
	zh, en := catalog[ZH], catalog[EN]
	if len(zh) == 0 || len(en) == 0 {
		t.Fatal("catalog not loaded")
	}
	for k, zv := range zh {
		ev, ok := en[k]
		if !ok {
			t.Errorf("英文缺 key: %s", k)
			continue
		}
		zp, ep := placeholders(zv), placeholders(ev)
		for p := range zp {
			if !ep[p] {
				t.Errorf("%s 占位符不一致: 中文有 {%s} 英文没有 (%q / %q)", k, p, zv, ev)
			}
		}
		for p := range ep {
			if !zp[p] {
				t.Errorf("%s 占位符不一致: 英文有 {%s} 中文没有 (%q / %q)", k, p, zv, ev)
			}
		}
	}
	for k := range en {
		if _, ok := zh[k]; ok {
			continue
		}
		if strings.HasPrefix(k, "plugin.") || strings.HasPrefix(k, "mcp.tool.") {
			continue // 仅英文覆盖层：中文默认来自插件代码/工具注册
		}
		t.Errorf("英文多出 key（且不是覆盖层）: %s", k)
	}
}
