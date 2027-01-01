package edgewaf

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oschwald/maxminddb-golang"
	"zjpanel/backend/internal/wafdetect"
)

type Request struct {
	Site, IP, Method, URI, Path, Protocol string
	Port, ServerPort                      int
	ServerIP                              string
	Headers                               http.Header
	Body                                  []byte
	Incomplete                            bool
	BodySkipped, IPRewritten              bool
	Scheme, Peer                          string
}

type Decision struct {
	BodyInspected bool
	Code          int
	Mitigation    string
	Proof         string
	Captcha       string
	Event         Event
}

type ruleMeter struct{ checks, matches, nanos atomic.Uint64 }

type compiledRule struct {
	ruleEntry
	meter      *ruleMeter
	agent      *regexp.Regexp
	ips        []netip.Prefix
	conditions []compiledCondition
}

type Engine struct {
	config         Config
	exceptions     wafdetect.Exceptions
	rules          []compiledRule
	asn            *maxminddb.Reader
	country        *maxminddb.Reader
	limits         limiter
	groups         map[string][]netip.Prefix
	bots           botWindow
	captchas       captchaStore
	verifications  verificationStore
	captchaEnabled bool
	reputation     reputationStore
	key            [32]byte
}

func Compile(dir string, c Config) (*Engine, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	e := &Engine{config: c, exceptions: wafdetect.Index(c.Exceptions)}
	if _, err := rand.Read(e.key[:]); err != nil {
		return nil, err
	}
	e.groups = make(map[string][]netip.Prefix, len(c.Groups))
	for name, ips := range c.Groups {
		for _, ip := range ips {
			p, _ := prefix(ip)
			e.groups[name] = append(e.groups[name], p)
		}
	}
	for _, p := range c.Profiles {
		if p.OnLimit == "captcha" || p.RiskAction == "captcha" || p.BotAction == "captcha" {
			e.captchaEnabled = true
		}
	}
	for _, r := range c.ruleEntries(false) {
		if r.Action == "captcha" {
			e.captchaEnabled = true
		}
		cr := compiledRule{ruleEntry: r, meter: &ruleMeter{}, ips: e.groups[r.IPGroup]}
		for _, condition := range r.Conditions {
			if condition.Location == "header" {
				condition.Name = http.CanonicalHeaderKey(condition.Name)
			}
			cr.conditions = append(cr.conditions, compiledCondition{condition, regexp.MustCompile(condition.Pattern)})
		}
		cr.agent, _ = regexp.Compile(r.Agent)
		if r.Country != "" && e.country == nil {
			var err error
			e.country, err = maxminddb.Open(filepath.Join(filepath.Dir(dir), "geoip", "GeoLite2-Country.mmdb"))
			if err != nil {
				e.Close()
				return nil, ErrInvalid
			}
		}
		if r.ASN != 0 && e.asn == nil {
			var err error
			e.asn, err = maxminddb.Open(filepath.Join(filepath.Dir(dir), "geoip", "GeoLite2-ASN.mmdb"))
			if err != nil {
				e.Close()
				return nil, ErrInvalid
			}
		}
		e.rules = append(e.rules, cr)
	}
	return e, nil
}

func (e *Engine) Close() {
	if e.asn != nil {
		_ = e.asn.Close()
	}
	if e.country != nil {
		_ = e.country.Close()
	}
}

// 同一请求中多条组合规则共用查询结果，不信任来自客户端的地理位置请求头。
type sourceInfo struct {
	country string
	asn     uint
}

func (e *Engine) source(ip string) sourceInfo {
	var info sourceInfo
	if e.country != nil {
		var rec struct {
			Country struct {
				Code string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		if e.country.Lookup(net.ParseIP(ip), &rec) == nil {
			info.country = rec.Country.Code
		}
	}
	if e.asn != nil {
		var rec struct {
			Number uint `maxminddb:"autonomous_system_number"`
		}
		if e.asn.Lookup(net.ParseIP(ip), &rec) == nil {
			info.asn = rec.Number
		}
	}
	return info
}

// 分类仅用于记录、挑战和限制，不能作为可信身份或免检凭据。
var (
	crawlerUA    = regexp.MustCompile(`(?i)(bot\b|crawler|spider|slurp|archiver)`)
	automationUA = regexp.MustCompile(`(?i)(headlesschrome|puppeteer|playwright|selenium|python-requests|go-http-client|curl/|wget/)`)
	// 只有声明为已知搜索引擎/抓取器的 UA 才能凭管理员核实的来源 IP 组标记 verified_crawler。
	knownCrawlers = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"googlebot", regexp.MustCompile(`(?i)(googlebot|google-inspectiontool|storebot-google|adsbot-google)`)},
		{"bingbot", regexp.MustCompile(`(?i)bingbot|adidxbot`)},
		{"baiduspider", regexp.MustCompile(`(?i)baiduspider`)},
		{"yandexbot", regexp.MustCompile(`(?i)yandex(?:bot|images|video)`)},
		{"duckduckbot", regexp.MustCompile(`(?i)duckduckbot`)},
		{"applebot", regexp.MustCompile(`(?i)applebot`)},
		{"sogou", regexp.MustCompile(`(?i)sogou web spider`)},
		{"360spider", regexp.MustCompile(`(?i)(360spider|haosouspider)`)},
		{"bytespider", regexp.MustCompile(`(?i)bytespider`)},
		{"gptbot", regexp.MustCompile(`(?i)(gptbot|oai-searchbot|chatgpt-user)`)},
		{"claudebot", regexp.MustCompile(`(?i)(claudebot|anthropic-ai)`)},
		{"ahrefsbot", regexp.MustCompile(`(?i)ahrefsbot`)},
		{"semrushbot", regexp.MustCompile(`(?i)semrushbot`)},
	}
)

func knownCrawler(ua string) string {
	for _, item := range knownCrawlers {
		if item.re.MatchString(ua) {
			return item.name
		}
	}
	return ""
}

func clientMatches(kind, ua string) bool {
	switch kind {
	case "":
		return true
	case "empty":
		return strings.TrimSpace(ua) == ""
	case "crawler":
		return crawlerUA.MatchString(ua)
	case "automation":
		return automationUA.MatchString(ua)
	default:
		return false
	}
}

func (r compiledRule) matches(q Request, src sourceInfo, now time.Time) bool {
	if r.Site != "" && r.Site != q.Site || r.Method != "" && r.Method != q.Method || !strings.HasPrefix(q.Path, r.Prefix) {
		return false
	}
	ua := q.Headers.Get("User-Agent")
	if !clientMatches(r.Client, ua) || !r.agent.MatchString(ua) {
		return false
	}
	if len(r.Hours) == 2 {
		h, a, b := now.UTC().Hour(), r.Hours[0], r.Hours[1]
		if (a < b && (h < a || h >= b)) || (a > b && h < a && h >= b) {
			return false
		}
	}
	if r.ASN != 0 && src.asn != r.ASN || r.Country != "" && src.country != r.Country {
		return false
	}
	if r.IPGroup == "" {
		return true
	}
	ip, _ := netip.ParseAddr(q.IP)
	for _, p := range r.ips {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// 只根据本机回传的 server_name 选择策略，不信任客户端 Host。交互验证仅证明浏览器可交互，
// 不豁免后续精确检测；所有请求类型由验证页处理，不按方法或 Accept 分流。
func (e *Engine) proof(q Request, period int64) string {
	h := hmac.New(sha256.New, e.key[:])
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d", q.Site, q.IP, q.Headers.Get("User-Agent"), period)
	return hex.EncodeToString(h.Sum(nil))
}

func (e *Engine) checkBrowser(q Request, now time.Time) string {
	t := now.Unix() / 300
	cookie, err := (&http.Request{Header: q.Headers}).Cookie("zjp_verified")
	if err == nil {
		for _, p := range []int64{t, t - 1} {
			if hmac.Equal([]byte(e.proof(q, p)), []byte(cookie.Value)) {
				return ""
			}
		}
	}
	return e.proof(q, t)
}

func (e *Engine) Evaluate(q Request, now time.Time) (decision Decision) {
	start := time.Now()
	var bodyInspected, suspicious bool
	defer func() {
		decision.Event.LatencyUS = time.Since(start).Microseconds()
		decision.BodyInspected = bodyInspected
		if w := reputationDelta(decision.Event, suspicious); w > 0 && q.IP != "" {
			e.reputation.bump(q.IP, w, now)
		}
	}()
	name, scope := e.config.resolve(q.Site, q.Path, q.Method)
	p := e.config.Profiles[name]
	if p.Mode == "off" {
		return Decision{}
	}
	ev := Event{Mode: p.Mode, Time: now, Site: q.Site, IP: q.IP, Profile: name, Method: q.Method, Path: short(q.Path, 512), Outcome: "allow", Partial: q.BodySkipped || q.Incomplete}
	key := q.Site + "|" + scope + "|" + q.IP
	finish := func(action, reason string) Decision {
		ev.Reason = reason
		ev.Action = action
		if ev.Confidence == "" {
			ev.Confidence = "policy"
			ev.Severity = "medium"
		}
		if reason != "custom" {
			ev.Custom, ev.Pack, ev.PackVersion = "", "", 0 // 先前只记录的规则不是最终拒绝原因。
		}
		ev.Outcome = "observe"
		d := Decision{Event: ev}
		if p.Mode != "block" || action == "log" || action == "allow" {
			return d
		}
		switch action {
		case "captcha":
			d.Code, d.Mitigation = 403, "captcha"
			d.Captcha = e.newCaptcha(q, now)
		case "challenge":
			d.Code, d.Mitigation = 403, "challenge"
			d.Proof = e.checkBrowser(q, now)
		case "limit":
			d.Code = 429
		case "ban":
			d.Event.BanUntil = e.limits.ban(key, p.BanSeconds, now)
			d.Code = 403
		case "unavailable":
			d.Code = 503
		case "size":
			d.Code = 413
		default:
			d.Code = 403
		}
		d.Event.Outcome = "requested"
		d.Event.Status = d.Code
		return d
	}
	// 正文读取/解压超限默认只缩小正文检查范围，不拒绝请求；精确命中其他规则仍可拦截。
	bodyOverLimit := q.Incomplete || len(q.Body) > p.BodyKB*1024
	if bodyOverLimit {
		ev.Partial = true
		if p.bodyLimitMode() == "block" {
			return finish("size", "incomplete")
		}
	}
	group := q.Site + "|" + scope
	limited, until := e.limits.check(group, key, p, now)
	if until.After(now) {
		ev.BanUntil = until
		return finish("deny", "temporary_ban")
	}
	verification := e.verificationKey(q, name)
	if action := e.verifications.action(verification, now); action != "" {
		if p.Mode == "block" && e.needsProof(action, q, now) {
			if d := finish(action, "rate"); d.Code != 0 {
				return d
			}
		}
		e.verifications.clear(verification)
	}
	if e.userLimited(q, p, group, now) {
		action := "limit"
		if p.OnLimit == "log" {
			action = "log"
		}
		if d := finish(action, "user_rate"); d.Code != 0 {
			return d
		}
	}
	if limited && e.needsProof(p.OnLimit, q, now) {
		d := finish(p.OnLimit, "rate")
		if d.Code != 0 {
			if d.Mitigation != "" {
				e.verifications.set(verification, d.Mitigation, now)
			}
			return d
		}
	}
	// 站点总量超限不代表当前访客有错。只限流或记录，不能据此封禁该 IP，也不依赖浏览器验证。
	if p.ScopeRate > 0 {
		over, _ := e.limits.check(group, group+"|*", Profile{Rate: p.ScopeRate, Burst: p.Burst}, now)
		if over {
			action := "limit"
			if p.OnLimit == "log" {
				action = "log"
			}
			if d := finish(action, "scope_rate"); d.Code != 0 {
				return d
			}
		}
	}
	// 先筛选适用规则，再决定需要解析哪些字段。站点 A 的字段规则不得让站点 B 承担解析成本或超时。
	src := e.source(q.IP)
	var rules []*compiledRule
	var needs map[string]bool
	for i := range e.rules {
		r := &e.rules[i]
		if !r.applies(q, src, now) {
			continue
		}
		rules = append(rules, r)
		for _, condition := range r.conditions {
			if needs == nil {
				needs = map[string]bool{}
			}
			needs[condition.Location] = true
		}
	}
	in := e.inspect(q, p, now, start, needs)
	ev.Evidence = in.evidence
	ev.RuleIDs = in.ruleIDs()
	if bodyOverLimit && p.bodyLimitMode() == "observe" && in.reason == "" {
		in.issueMode("incomplete", "observe")
	}
	ev.Partial = in.partial
	bodyInspected = in.bodyInspected
	ev.Risk = in.score()
	if e.reputation.value(q.IP, now) >= reputationThreshold {
		ev.Signals = append(ev.Signals, "history")
		ev.Risk += signalWeight("history")
	}
	suspicious = e.botSignals(q, p, now, &ev)
	for _, sig := range ev.Signals {
		if sig != "history" {
			ev.Risk += signalWeight(sig)
		}
	}
	if p.ParseMode == "observe" || p.ParseMode == "block" {
		if issue := ambiguity(q, in.invalidForm); issue != "" {
			ev.Partial, bodyInspected = true, false
			ev.Signals = append(ev.Signals, issue)
			if p.ParseMode == "block" {
				return finish("deny", issue)
			}
			finish("log", issue)
		}
	}
	// allow 只终止后续组合访问规则，绝不绕过内容检测、限流和独立行为策略。
	for _, r := range rules {
		if !r.matchFields(&in) || !e.needsProof(r.Action, q, now) {
			continue
		}
		if ev.Custom != "" && r.Action == "log" {
			continue
		}
		ev.Custom, ev.Pack, ev.PackVersion = r.Name, r.pack, r.version
		d := finish(r.Action, "custom")
		if r.Severity != "" {
			d.Event.Severity = r.Severity
			ev.Severity = r.Severity
		}
		if d.Code != 0 {
			return d
		}
		if r.Action != "log" {
			break
		}
	}
	// 超时默认关闭拒绝：不丢弃超时前已获得的精确证据，也不再把精确命中降级成超时日志。
	if in.overBudget() {
		ev.Partial, bodyInspected = true, false
		if p.timeoutMode() == "block" {
			return finish("unavailable", "budget")
		}
		if p.timeoutMode() == "observe" && in.reason == "" {
			in.issueMode("budget", "observe")
		}
	}
	h, reason := in.primary, in.reason
	// 分数和行为策略只补充未被确定性规则拒绝的请求；严格动作优先于交互验证。
	if reason == "" || in.observe {
		action, source := "", ""
		if suspicious && e.needsProof(p.BotAction, q, now) {
			action, source = p.BotAction, "bot"
		}
		if p.RiskThreshold > 0 && ev.Risk >= p.RiskThreshold && e.needsProof(p.RiskAction, q, now) && actionRank(p.RiskAction) > actionRank(action) {
			action, source = p.RiskAction, "risk"
		}
		if action != "" {
			return finish(action, source)
		}
	}
	if reason == "" || in.observe && ev.Reason != "" {
		return Decision{Event: ev}
	}
	if reason == "incomplete" && !in.observe {
		return finish("size", reason)
	}
	if h.Rule != 0 {
		ev.Location = h.Location
		ev.Confidence = h.Confidence()
		ev.Severity = "high"
		if h.Weak || h.RequestOnly {
			ev.Severity = "medium"
		}
		ev.Rule, ev.Param = h.Rule, h.Param
	}
	if in.observe {
		return finish("log", reason)
	}
	return finish("deny", reason)
}

func short(s string, n int) string { return strings.ToValidUTF8(s[:min(len(s), n)], "") }
