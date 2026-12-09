package httpapi

import (
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/security"
	wafl "zjpanel/backend/internal/waf"
)

// localizeWafView 只覆盖内置规则名称/说明；用户自建规则是用户数据，原样保留。
func localizeWafView(v wafl.View, loc i18n.Locale) wafl.View {
	rules := append([]wafl.Rule(nil), v.Rules...)
	for i := range rules {
		if !rules[i].Builtin {
			continue
		}
		base := "waf.rule." + rules[i].ID
		if s, ok := i18n.Lookup(loc, base+".name"); ok {
			rules[i].Name = s
		}
		if s, ok := i18n.Lookup(loc, base+".desc"); ok {
			rules[i].Desc = s
		}
	}
	v.Rules = rules
	return v
}

// localizeWafHits 覆盖命中记录里的内置规则名。
func localizeWafHits(hits []wafl.Hit, loc i18n.Locale) []wafl.Hit {
	out := append([]wafl.Hit(nil), hits...)
	for i := range out {
		if s, ok := i18n.Lookup(loc, "waf.rule."+out[i].RuleID+".name"); ok {
			out[i].RuleName = s
		}
	}
	return out
}

// localizeSecurityEvents 覆盖安全中心的告警类别名；detail 是攻击证据原文，
// 含 IP/请求路径/载荷片段，按数据保留。
func localizeSecurityEvents(events []security.Event, loc i18n.Locale) []security.Event {
	out := append([]security.Event(nil), events...)
	for i := range out {
		if key := securityKindKey(out[i].Kind); key != "" {
			if s, ok := i18n.Lookup(loc, key); ok {
				out[i].Kind = s
			}
		}
	}
	return out
}

// localizeWafStats 覆盖概况 Top 规则名（内置规则按反向名称表映射）。
func localizeWafStats(st wafl.Stats, loc i18n.Locale) wafl.Stats {
	out := st
	if len(st.TopRules) == 0 {
		return out
	}
	out.TopRules = append([]wafl.KV(nil), st.TopRules...)
	for i := range out.TopRules {
		if id, ok := wafRuleNameToID[out.TopRules[i].Name]; ok {
			if s, ok := i18n.Lookup(loc, "waf.rule."+id+".name"); ok {
				out.TopRules[i].Name = s
			}
		}
	}
	return out
}

var wafRuleNameToID = map[string]string{
	"SQL 注入":      "sqli",
	"XSS 跨站脚本":    "xss",
	"命令/代码执行":     "rce",
	"路径穿越/文件读取":   "lfi",
	"Webshell 访问": "webshell",
	"扫描器 UA":      "scanner",
	"敏感路径探测":      "sensitive",
}

func securityKindKey(kind string) string {
	switch kind {
	case "扫描探测":
		return "security.kind.scan"
	case "暴力破解":
		return "security.kind.bruteforce"
	case "CC 攻击":
		return "security.kind.cc"
	case "站点失血":
		return "security.kind.siteloss"
	case "地区突变":
		return "security.kind.region"
	case "L4 攻击":
		return "security.kind.l4"
	case "面板登录爆破":
		return "security.kind.panel_login_bruteforce"
	}
	return ""
}
