package waf

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/wafdetect"
)

// 自定义正则只在配置变更时编译。
type compiledRule struct {
	rule Rule
	re   *regexp.Regexp
}

type engineSnap struct {
	rules []*compiledRule
	mode  string // 全局处置模式
}

// Engine 无锁读的规则引擎：配置变更时整体替换快照，热路径只做一次原子读。
type Engine struct {
	snap atomic.Pointer[engineSnap]
	mu   sync.Mutex
}

func NewEngine() *Engine {
	e := &Engine{}
	e.snap.Store(&engineSnap{})
	return e
}

// Compile 校验自定义规则正则是否可编译（保存前先校验，避免坏规则进配置）。
func Compile(pattern string) (*regexp.Regexp, error) {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return nil, fmt.Errorf("正则不能为空")
	}
	if len(p) > 2000 {
		return nil, fmt.Errorf("正则过长（上限 2000 字符）")
	}
	re, err := regexp.Compile("(?i)" + p)
	if err != nil {
		return nil, fmt.Errorf("正则无法编译: %v", err)
	}
	return re, nil
}

// Rebuild 用最新规则集与处置模式重建快照；非法自定义规则跳过并返回告警。
func (e *Engine) Rebuild(rules []Rule, mode string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []*compiledRule
	var warns []string
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		c := &compiledRule{rule: r}
		if r.Builtin {
			if !isBuiltin(r.ID) {
				continue
			}
		} else {
			re, err := Compile(r.Pattern)
			if err != nil {
				warns = append(warns, i18n.L("waf.warn.rule_skipped", map[string]any{"rule": r.Name, "error": err}))
				continue
			}
			c.re = re
		}
		out = append(out, c)
	}
	if mode != ActionBlock {
		mode = ActionObserve
	}
	e.snap.Store(&engineSnap{rules: out, mode: mode})
	return warns
}

// Rules 当前生效规则条数（快照，供状态展示）。
func (e *Engine) Rules() int {
	s := e.snap.Load()
	if s == nil {
		return 0
	}
	return len(s.rules)
}

// Evaluate 对一次请求跑全部规则，返回命中的 Hit 列表（不做封禁决策，由服务层处理）。
func (e *Engine) Evaluate(req Request) []Hit { return e.evaluate(req, logPolicy{}) }

func (e *Engine) evaluate(req Request, policy logPolicy) []Hit {
	s := e.snap.Load()
	if s == nil || len(s.rules) == 0 {
		return nil
	}
	matches := builtinMatches(req, policy.exceptions)
	var sc *scan
	var hits []Hit
	for _, c := range s.rules {
		action, severity := c.rule.Action, c.rule.Severity
		var snippet string
		var evidence wafdetect.Evidence
		if c.rule.Builtin {
			h, ok := matches[c.rule.ID]
			if !ok {
				continue
			}
			// 日志层只能处置后续请求。仅够拒绝当前请求的证据不能累计为 IP 封禁。
			evidence = h.Evidence(h.RequestOnly || c.rule.Action == ActionObserve || policy.unavailable || s.mode == ActionObserve)
			snippet = clip(h.Value, 160)
			switch h.Strength() {
			case wafdetect.Weak:
				severity = SevLow
			case wafdetect.RequestOnly:
				severity = SevMedium
			}
			if evidence.Observe {
				action = ActionObserve
			}
		} else {
			if sc == nil {
				sc = newScan(req)
			}
			var ok bool
			snippet, ok = matchCustom(c, sc)
			if !ok {
				continue
			}
		}
		if s.mode == ActionObserve {
			action = ActionObserve
		}
		h := Hit{
			RequestID: req.RequestID, Revision: policy.revision, Detector: evidence.Rule,
			Location: evidence.Location, Param: evidence.Param, Confidence: evidence.Confidence(),
			Time: req.Time, RuleID: c.rule.ID, RuleName: c.rule.Name, Category: c.rule.Category,
			Severity: severity, Action: action, Site: req.Site, IP: req.IP,
			Country: req.Country, Method: req.Method, Path: clip(req.Path, 512), Snippet: snippet,
			UA: clip(req.UA, 200), Status: req.Status, Count: 1,
		}
		if h.Time.IsZero() {
			h.Time = nowFunc()
		}
		hits = append(hits, h)
	}
	return hits
}

func matchCustom(c *compiledRule, sc *scan) (string, bool) {
	for _, field := range c.rule.Scope {
		switch strings.ToLower(field) {
		case "url", "path":
			if c.re.MatchString(sc.pathD) {
				return clip(sc.pathD, 160), true
			}
		case "query":
			if sc.queryD != "" && c.re.MatchString(sc.queryD) {
				return clip(sc.queryD, 160), true
			}
		case "ua":
			if c.re.MatchString(sc.ua) {
				return clip(sc.ua, 160), true
			}
		case "referer":
			if c.re.MatchString(sc.referer) {
				return clip(sc.referer, 160), true
			}
		case "any", "":
			full := sc.pathD
			if sc.queryD != "" {
				full += "?" + sc.queryD
			}
			if c.re.MatchString(full) || (sc.ua != "" && c.re.MatchString(sc.ua)) ||
				(sc.referer != "" && c.re.MatchString(sc.referer)) {
				return clip(full, 160), true
			}
		}
	}
	return "", false
}
