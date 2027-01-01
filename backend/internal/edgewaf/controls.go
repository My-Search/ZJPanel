package edgewaf

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/wafdetect"
)

func (e *Engine) contains(group, addr string) bool {
	if group == "" {
		return false
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	for _, prefix := range e.groups[group] {
		if prefix.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

// 标识只在内存中使用，策略切换后无法跨版本关联账号或会话。
func (e *Engine) opaque(domain, value string) string {
	h := hmac.New(sha256.New, e.key[:])
	h.Write([]byte(domain + "\x00" + value))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (e *Engine) userLimited(q Request, p Profile, scope string, now time.Time) bool {
	if p.UserRate == 0 || !e.contains(p.IdentityPeers, q.Peer) {
		return false
	}
	values := q.Headers.Values(p.UserHeader)
	if len(values) != 1 || len(values[0]) > 256 || strings.TrimSpace(values[0]) == "" || strings.ContainsAny(values[0], ",\r\n\x00") {
		return false
	}
	key := scope + "|user:" + e.opaque("identity", strings.TrimSpace(values[0]))
	over, _ := e.limits.check(scope, key, Profile{Rate: p.UserRate, Burst: p.Burst}, now)
	return over
}

// 每个站点、来源只保留一个短窗口。会话变动和探测目标都封顶，绝不保存 Cookie 原文。
type botWindow struct {
	mu      sync.Mutex
	clients map[string]*botSample
	sweep   time.Time
}
type botSample struct {
	start            time.Time
	n                int
	probes, sessions map[string]bool
}

func (p Profile) botPolicy() (minSignals int, window time.Duration, velocity, probes, sessions int) {
	minSignals, window, velocity, probes, sessions = 2, 10*time.Second, 40, 4, 5
	if p.BotMinSignals > 0 {
		minSignals = p.BotMinSignals
	}
	if p.BotWindow > 0 {
		window = time.Duration(p.BotWindow) * time.Second
	}
	if p.BotVelocity > 0 {
		velocity = p.BotVelocity
	}
	if p.BotProbes > 0 {
		probes = p.BotProbes
	}
	if p.BotSessions > 0 {
		sessions = p.BotSessions
	}
	return
}

// signalWeight 是多信号风险与行为综合评估的固定权重；同一信号只计一次。
func signalWeight(signal string) int {
	switch signal {
	case "reputation":
		return 8
	case "history":
		return 8
	case "client":
		return 6
	case "headers":
		return 4
	case "velocity":
		return 8
	case "enumeration":
		return 10
	case "sessions":
		return 6
	case "encoding", "normalization", "unreadable":
		return 6
	default:
		return 4
	}
}

// botSignals 只补充多信号证据，不单独作为可信身份或免检凭据。已知爬虫还必须来自管理员核实 IP 组。
func (e *Engine) botSignals(q Request, p Profile, now time.Time, ev *Event) bool {
	signals := append([]string(nil), ev.Signals...)
	if p.BotAction == "" {
		ev.Signals = signals
		return false
	}
	ua := q.Headers.Get("User-Agent")
	known := knownCrawler(ua)
	crawler := clientMatches("crawler", ua)
	if known != "" && e.contains(p.TrustedCrawlers, q.IP) && !clientMatches("automation", ua) {
		ev.Bot = "verified_crawler"
		ev.Signals = signals
		return false
	}
	switch {
	case crawler:
		ev.Bot = "crawler"
	case clientMatches("automation", ua):
		ev.Bot = "automation"
	case strings.TrimSpace(ua) == "":
		ev.Bot = "unknown"
	case strings.Contains(ua, "Mozilla/"):
		ev.Bot = "browser"
	default:
		ev.Bot = "api"
	}
	if e.contains(p.Reputation, q.IP) {
		signals = append(signals, "reputation")
	}
	if ev.Bot == "unknown" || ev.Bot == "automation" || crawler {
		signals = append(signals, "client")
	}
	if ev.Bot == "browser" && q.Headers.Get("Accept") == "" && q.Headers.Get("Accept-Language") == "" {
		signals = append(signals, "headers")
	}
	probe := wafdetect.ProbeTarget(q.Path)
	var session string
	if p.SessionCookie != "" {
		if cookie, err := (&http.Request{Header: q.Headers}).Cookie(p.SessionCookie); err == nil && cookie.Value != "" {
			session = e.opaque("session", cookie.Value)
		}
	}
	minSignals, window, velocity, probeLimit, sessionLimit := p.botPolicy()
	w := &e.bots
	w.mu.Lock()
	if w.clients == nil {
		w.clients = map[string]*botSample{}
	}
	if !now.Before(w.sweep) {
		for k, v := range w.clients {
			if now.Sub(v.start) >= window {
				delete(w.clients, k)
			}
		}
		w.sweep = now.Add(window)
	}
	key := q.Site + "|" + q.IP
	v := w.clients[key]
	if (v == nil && len(w.clients) < 32768) || (v != nil && now.Sub(v.start) >= window) {
		v = &botSample{start: now}
		w.clients[key] = v
	}
	if v != nil {
		v.n++
		if probe != "" && len(v.probes) < probeLimit {
			if v.probes == nil {
				v.probes = map[string]bool{}
			}
			v.probes[probe] = true
		}
		if session != "" && len(v.sessions) < sessionLimit {
			if v.sessions == nil {
				v.sessions = map[string]bool{}
			}
			v.sessions[session] = true
		}
		if v.n >= velocity {
			signals = append(signals, "velocity")
		}
		if len(v.probes) >= probeLimit {
			signals = append(signals, "enumeration")
			ev.Bot = "scanner"
		}
		if len(v.sessions) >= sessionLimit {
			signals = append(signals, "sessions")
		}
	}
	w.mu.Unlock()
	ev.Signals = slices.Compact(signals)
	// 单个 UA、一次缺头或信誉命中不足以触发处置。
	return len(ev.Signals) >= minSignals
}

// 动态 IP 信誉只记录最近十分钟内由本机判定的可疑行为，按时间衰减，不写入事件库。
const (
	reputationThreshold = 16
	reputationWindow    = 10 * time.Minute
	reputationCap       = 4096
)

type reputationStore struct {
	mu      sync.Mutex
	entries map[string]*reputationEntry
	sweep   time.Time
}
type reputationEntry struct {
	score   int
	expires time.Time
}

func (r *reputationStore) bump(ip string, weight int, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = map[string]*reputationEntry{}
	}
	if !now.Before(r.sweep) {
		for k, v := range r.entries {
			if !v.expires.After(now) {
				delete(r.entries, k)
			}
		}
		r.sweep = now.Add(time.Minute)
	}
	v := r.entries[ip]
	if v == nil {
		if len(r.entries) >= reputationCap {
			return
		}
		v = &reputationEntry{}
		r.entries[ip] = v
	}
	v.score = min(v.score+weight, 100)
	v.expires = now.Add(reputationWindow)
}
func (r *reputationStore) value(ip string, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.entries[ip]
	if v == nil || !v.expires.After(now) {
		return 0
	}
	return v.score
}
func reputationDelta(ev Event, suspicious bool) int {
	if suspicious {
		return 8
	}
	switch ev.Reason {
	case "rate", "scope_rate", "user_rate", "encoding", "normalization", "unreadable", "incomplete", "budget":
		return 4
	}
	if ev.Rule != 0 || ev.RuleIDs != "" {
		return 6
	}
	return 0
}

// 风险按独立规则权重累计，同参数重复出现不加权。观察/关闭的检测器不参与自动处置。
func riskWeight(rule int) int {
	switch rule {
	case RuleDangerousMethod:
		return 4
	case RulePathTraversal, wafdetect.SSRF, wafdetect.XXE, wafdetect.NoSQL, wafdetect.LDAP, wafdetect.XPath:
		return 8
	case RuleSensitivePath, wafdetect.Protocol:
		return 4
	case RuleSQLi, RuleRCE, RuleWebshell:
		return 12
	case RuleXSS, RuleLFI, wafdetect.RFI, wafdetect.SSTI:
		return 10
	case wafdetect.Upload:
		return 6
	default:
		return 6
	}
}

func (in *inspection) score() int {
	seen := map[int]bool{}
	total := 0
	for _, h := range in.evidence {
		if !h.Weak || seen[h.Rule] || in.profile.RuleModes[h.Rule] == "observe" || in.profile.Inspection != "block" && (h.Rule >= wafdetect.RFI || h.Location != "query" && h.Location != "form" && h.Location != "path") {
			continue
		}
		seen[h.Rule] = true
		total += riskWeight(h.Rule)
	}
	return total
}

func (e *Engine) needsProof(action string, q Request, now time.Time) bool {
	switch action {
	case "challenge":
		return e.checkBrowser(q, now) != ""
	case "captcha":
		return !e.captchaVerified(q, now)
	default:
		return true
	}
}

func (r *compiledRule) applies(q Request, src sourceInfo, now time.Time) bool {
	if r.Expires != 0 && now.Unix() >= r.Expires {
		return false
	}
	start := time.Now()
	ok := r.matches(q, src, now)
	r.meter.checks.Add(1)
	r.meter.nanos.Add(uint64(time.Since(start)))
	return ok
}
func (r *compiledRule) matchFields(in *inspection) bool {
	start := time.Now()
	ok := in.matches(r.conditions)
	r.meter.nanos.Add(uint64(time.Since(start)))
	if ok {
		r.meter.matches.Add(1)
	}
	return ok
}
