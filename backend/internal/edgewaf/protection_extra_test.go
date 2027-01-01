package edgewaf

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/wafdetect"
)

// 请求规范化与异常编码的处置完全由 ParseMode 决定，off 不做解析异常判定。
func TestAmbiguityDisposition(t *testing.T) {
	now := time.Now()
	cases := map[string]struct {
		mutate func(*Request)
		reason string
	}{
		"invalid percent":  {func(q *Request) { q.Path, q.URI = "/a%ZZ", "/a%ZZ" }, "encoding"},
		"non utf8":         {func(q *Request) { q.Path, q.URI = "/caf%C3%28", "/caf%C3%28" }, "encoding"},
		"backslash":        {func(q *Request) { q.Path, q.URI = `/a\b`, "/a%5Cb" }, "normalization"},
		"rewrite mismatch": {func(q *Request) { q.Path, q.URI = "/rewritten", "/original" }, "normalization"},
		"unreadable body":  {func(q *Request) { q.BodySkipped = true }, "unreadable"},
	}
	build := func(mode string) *Engine {
		c := policy()
		p := c.Profiles["live"]
		p.ParseMode = mode
		c.Profiles["live"] = p
		return checkedEngine(t, c)
	}
	off, observe, block := build("off"), build("observe"), build("block")
	for name, tc := range cases {
		q := sample()
		tc.mutate(&q)
		if d := off.Evaluate(q, now); d.Event.Reason == tc.reason || slices.Contains(d.Event.Signals, tc.reason) {
			t.Fatalf("%s: off mode must not emit parse anomaly: %+v", name, d)
		}
		if d := observe.Evaluate(q, now); d.Code != 0 || d.Event.Reason != tc.reason || d.Event.Outcome != "observe" {
			t.Fatalf("%s: observe: %+v", name, d)
		}
		if d := block.Evaluate(q, now); d.Code != 403 || d.Event.Reason != tc.reason {
			t.Fatalf("%s: block: %+v", name, d)
		}
	}
	// 同时命中确定性攻击规则的歧义请求：block 策略优先按编码歧义拒绝，observe 仅记录歧义信号、确定性检测继续生效。
	for _, mutate := range []func(*Request){
		func(q *Request) { q.Path, q.URI = "/a%00", "/a%00" },
	} {
		q := sample()
		mutate(&q)
		if d := block.Evaluate(q, now); d.Code != 403 || d.Event.Reason != "encoding" {
			t.Fatalf("block precedence: %+v", d)
		}
		if d := observe.Evaluate(q, now); d.Event.Reason == "encoding" || !slices.Contains(d.Event.Signals, "encoding") {
			t.Fatalf("observe should log ambiguity without taking over deterministic rule: %+v", d)
		}
	}
}

func TestProtectionProfileValidation(t *testing.T) {
	base := policy()
	valid := []struct {
		name   string
		change func(*Profile, *Config)
	}{
		{"risk and bot thresholds", func(p *Profile, _ *Config) {
			p.RiskThreshold, p.RiskAction = 8, "deny"
			p.BotMinSignals, p.BotWindow, p.BotAction = 2, 10, "challenge"
		}},
		{"trusted identity and response audit", func(p *Profile, _ *Config) {
			p.UserRate, p.UserHeader, p.IdentityPeers = 5, "X-Auth-User", "proxies"
			p.TrustedCrawlers = "proxies"
			p.ResponseHeaders, p.ResponseKB, p.ResponseMIME = true, 4, []string{"text/plain", "application/json"}
		}},
	}
	for _, tt := range valid {
		c := base
		c.Groups = map[string][]string{"proxies": {"10.0.0.0/8"}}
		p := c.Profiles["live"]
		tt.change(&p, &c)
		c.Profiles["live"] = p
		if err := c.validate(); err != nil {
			t.Errorf("valid profile %q rejected: %v", tt.name, err)
		}
	}
	invalid := []struct {
		name   string
		change func(*Profile)
	}{
		{"risk threshold one", func(p *Profile) { p.RiskThreshold = 1 }},
		{"risk action without threshold", func(p *Profile) { p.RiskAction = "deny" }},
		{"risk action unsupported", func(p *Profile) { p.RiskThreshold, p.RiskAction = 8, "block" }},
		{"bot signals without action", func(p *Profile) { p.BotMinSignals = 2 }},
		{"bot window too short", func(p *Profile) { p.BotWindow = 4 }},
		{"unknown identity group", func(p *Profile) { p.UserRate, p.UserHeader, p.IdentityPeers = 5, "X-Auth-User", "missing" }},
		{"identity rate missing header", func(p *Profile) { p.UserRate, p.IdentityPeers = 5, "proxies" }},
		{"forwarded identity header", func(p *Profile) { p.UserHeader = "X-Forwarded-User" }},
		{"invalid identity header", func(p *Profile) { p.UserHeader = "X-User_Id" }},
		{"invalid session cookie", func(p *Profile) { p.SessionCookie = "bad cookie" }},
		{"response size out of range", func(p *Profile) { p.ResponseKB = 65 }},
		{"invalid response mime", func(p *Profile) { p.ResponseMIME = []string{"text"} }},
		{"empty parse mode", func(p *Profile) { p.ParseMode = "" }},
		{"legacy parse mode", func(p *Profile) { p.ParseMode = "legacy" }},
		{"empty inspection", func(p *Profile) { p.Inspection = "" }},
		{"invalid inspection", func(p *Profile) { p.Inspection = "legacy" }},
	}
	for _, tt := range invalid {
		c := base
		c.Groups = map[string][]string{"proxies": {"10.0.0.0/8"}}
		p := c.Profiles["live"]
		tt.change(&p)
		c.Profiles["live"] = p
		if !errors.Is(c.validate(), ErrInvalid) {
			t.Errorf("invalid profile %q accepted", tt.name)
		}
	}
}

func TestRiskWeights(t *testing.T) {
	in := inspection{
		profile: Profile{Inspection: "block"},
		evidence: []wafdetect.Evidence{
			{Rule: RuleSQLi, Weak: true, Location: "query"},
			{Rule: RuleSQLi, Weak: true, Location: "form"},
			{Rule: wafdetect.SSRF, Weak: true, Location: "query"},
			{Rule: RuleXSS, Weak: false, Location: "query"},
			{Rule: RuleSQLi, Weak: true, Location: "query"},
		},
	}
	if got := in.score(); got != 20 {
		t.Fatalf("weighted score = %d, want 20", got)
	}
	in.profile.RuleModes = map[int]string{RuleSQLi: "observe"}
	if got := in.score(); got != 8 {
		t.Fatalf("observed rule must not score: %d", got)
	}
}

func TestRiskAndReputationSignals(t *testing.T) {
	c := policy()
	p := c.Profiles["live"]
	p.RiskThreshold, p.RiskAction = 8, "deny"
	p.Inspection = "block"
	c.Profiles["live"] = p
	e := checkedEngine(t, c)
	now := time.Now()
	q := sample()
	q.IP = "192.0.2.77"
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Risk != 0 {
		t.Fatal("fresh source flagged", d)
	}
	e.reputation.bump(q.IP, 16, now)
	d := e.Evaluate(q, now)
	if d.Code != 403 || d.Event.Reason != "risk" || strings.Join(d.Event.Signals, ",") != "history" || d.Event.Risk != 8 {
		t.Fatalf("history reputation not scored: %+v", d)
	}
	if got := e.reputation.value(q.IP, now.Add(reputationWindow+time.Second)); got != 0 {
		t.Fatal("reputation did not expire", got)
	}
}

func botPolicyConfig(t *testing.T) *Engine {
	t.Helper()
	c := policy()
	c.Groups["verified"] = []string{"192.0.2.0/24"}
	c.Groups["bad"] = []string{"198.51.100.0/24"}
	p := c.Profiles["live"]
	p.BotAction, p.TrustedCrawlers, p.Reputation, p.SessionCookie = "deny", "verified", "bad", "sid"
	p.BotMinSignals, p.BotWindow, p.BotVelocity, p.BotProbes, p.BotSessions = 2, 10, 3, 3, 3
	p.Inspection = "block"
	c.Profiles["live"] = p
	return checkedEngine(t, c)
}

func TestBotSignalsAndVerifiedCrawler(t *testing.T) {
	e := botPolicyConfig(t)
	now := time.Now()
	q := sample()
	q.Headers.Set("User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)")
	q.IP = "192.0.2.5"
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Bot != "verified_crawler" {
		t.Fatalf("verified crawler blocked: %+v", d)
	}
	// 自称爬虫但不在核实 IP 组内：单靠 UA 不足，重复触发速度阈值后才处置。
	q.IP = "203.0.113.9"
	for i := 0; i < 2; i++ {
		if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Bot != "crawler" {
			t.Fatalf("unverified crawler alone blocked: %+v", d)
		}
	}
	if d := e.Evaluate(q, now); d.Code != 403 || d.Event.Reason != "bot" || !strings.Contains(strings.Join(d.Event.Signals, ","), "velocity") {
		t.Fatalf("velocity signal not enforced: %+v", d)
	}
	// 自动化客户端 + 本地不良来源组，两个独立信号触发行为处置。
	q = sample()
	q.IP = "198.51.100.9"
	q.Headers.Set("User-Agent", "python-requests/2.31")
	d := e.Evaluate(q, now)
	if d.Code != 403 || d.Event.Reason != "bot" || d.Event.Bot != "automation" || len(d.Event.Signals) != 2 {
		t.Fatalf("automation + reputation: %+v", d)
	}
	// 普通浏览器在阈值内不误判。
	q = sample()
	q.IP = "192.0.2.90"
	if d := e.Evaluate(q, now); d.Code != 0 || d.Event.Bot != "browser" || len(d.Event.Signals) != 0 {
		t.Fatalf("normal browser flagged: %+v", d)
	}
	// 轮换会话 + 速度阈值：会话只保存不可逆摘要。
	q = sample()
	q.IP = "192.0.2.91"
	for i := 1; i <= 2; i++ {
		q.Headers.Set("Cookie", "sid=session-"+strconv.Itoa(i))
		if d := e.Evaluate(q, now); d.Code != 0 {
			t.Fatalf("threshold too low: %+v", d)
		}
	}
	q.Headers.Set("Cookie", "sid=session-3")
	d = e.Evaluate(q, now)
	if d.Code != 403 || d.Event.Reason != "bot" || !strings.Contains(strings.Join(d.Event.Signals, ","), "sessions") {
		t.Fatalf("session rotation not detected: %+v", d)
	}
	if strings.Contains(strings.Join(d.Event.Signals, ","), "session-") {
		t.Fatal("raw cookie leaked")
	}
}

func TestUserIdentityRateLimit(t *testing.T) {
	c := policy()
	c.Groups["proxies"] = []string{"192.0.2.0/24"}
	p := c.Profiles["live"]
	p.UserRate, p.UserHeader, p.IdentityPeers, p.Burst, p.OnLimit = 1, "X-Auth-User", "proxies", 0, "limit"
	p.Mode = "block"
	c.Profiles["live"] = p
	e := checkedEngine(t, c)
	now := time.Now()
	q := sample()
	q.Peer = "192.0.2.10"
	q.Headers.Set("X-Auth-User", "alice")
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatalf("first user request: %+v", d)
	}
	if d := e.Evaluate(q, now); d.Code != 429 || d.Event.Reason != "user_rate" {
		t.Fatalf("second user request: %+v", d)
	}
	// 另一个账号独立计数。
	q.Headers.Set("X-Auth-User", "bob")
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatal("identity buckets shared", d)
	}
	// 非可信直连代理伪造身份头必须忽略。
	for i := 0; i < 3; i++ {
		forged := sample()
		forged.Peer = "203.0.113.8"
		forged.Headers.Set("X-Auth-User", "alice")
		if d := e.Evaluate(forged, now); d.Code != 0 {
			t.Fatal("untrusted peer header was trusted", d)
		}
	}
	// 重复身份头和含逗号的值都拒绝解析，不进入限流桶。
	for _, values := range [][]string{{"carol", "carol"}, {"dave,evil"}} {
		bad := sample()
		bad.Peer = "192.0.2.10"
		bad.Headers[http.CanonicalHeaderKey("X-Auth-User")] = values
		for i := 0; i < 2; i++ {
			if d := e.Evaluate(bad, now); d.Code != 0 {
				t.Fatal("malformed identity accepted", d)
			}
		}
	}
}

func TestCaptchaLifecycleAndThrottle(t *testing.T) {
	e := checkedEngine(t, policy())
	now := time.Now()
	q := sample()
	first := e.newCaptcha(q, now)
	id, image, ok := strings.Cut(first, ":")
	if !ok || len(image) < 100 {
		t.Fatal("captcha not issued")
	}
	p := e.captchas.pending[id]
	wrongAnswer := "000000"
	if p.answer == wrongAnswer {
		wrongAnswer = "111111"
	}
	wrong := sample()
	wrong.Headers.Set("X-Zjp-Captcha", id+":"+wrongAnswer)
	if got := e.solve(wrong, now); got != "" {
		t.Fatal("wrong answer accepted")
	}
	// 同一条验证码只能提交一次。
	retry := sample()
	retry.Headers.Set("X-Zjp-Captcha", id+":"+p.answer)
	if e.solve(retry, now) != "" {
		t.Fatal("captcha id reusable")
	}
	// 正确答案绑定站点、IP 与 UA；变化后不可通过。
	fresh := e.newCaptcha(q, now)
	id, _, _ = strings.Cut(fresh, ":")
	p = e.captchas.pending[id]
	otherUA := sample()
	otherUA.Headers.Set("User-Agent", "OtherBrowser/1.0")
	otherUA.Headers.Set("X-Zjp-Captcha", id+":"+p.answer)
	if e.solve(otherUA, now) != "" {
		t.Fatal("binding ignored")
	}
	// 连续失败达到阈值后暂停签发，窗口过后恢复。
	q.IP = "192.0.2.55"
	bad := sample()
	bad.IP = q.IP
	for i := 0; i < captchaMaxFailures; i++ {
		item := e.newCaptcha(q, now)
		if item == "" {
			t.Fatalf("blocked before threshold at %d", i)
		}
		id, _, _ = strings.Cut(item, ":")
		p = e.captchas.pending[id]
		wrongAnswer = "000000"
		if p.answer == wrongAnswer {
			wrongAnswer = "111111"
		}
		bad.Headers.Set("X-Zjp-Captcha", id+":"+wrongAnswer)
		e.solve(bad, now)
	}
	if e.newCaptcha(q, now) != "" {
		t.Fatal("failures did not throttle issuance")
	}
	if e.newCaptcha(q, now.Add(captchaFailWindow+time.Second)) == "" {
		t.Fatal("throttle did not expire")
	}
	// 正常验证后返回可用于 Cookie 的证明，后续请求带证明即可放行。
	q = sample()
	issued := e.newCaptcha(q, now)
	id, _, _ = strings.Cut(issued, ":")
	p = e.captchas.pending[id]
	solve := sample()
	solve.Headers.Set("X-Zjp-Captcha", id+":"+p.answer)
	if proof := e.solve(solve, now); proof == "" || !e.captchaVerifiedWith(solve, now, proof) {
		t.Fatal("valid captcha solution not verifiable")
	}
}

func (e *Engine) captchaVerifiedWith(q Request, now time.Time, proof string) bool {
	q.Headers.Set("Cookie", "zjp_captcha="+proof)
	return e.captchaVerified(q, now)
}

func TestChallengeProof(t *testing.T) {
	c := policy()
	c.Rules = []Rule{{Name: "verify", Action: "challenge", Prefix: "/verify"}}
	e := checkedEngine(t, c)
	now := time.Now()
	q := sample()
	q.URI = "/verify"
	q.Path = "/verify"
	d := e.Evaluate(q, now)
	if d.Code != 403 || d.Mitigation != "challenge" || d.Proof == "" || d.Event.Reason != "custom" {
		t.Fatalf("challenge response: %+v", d)
	}
	token := d.Proof
	if e.solveChallenge(q, now, token+":1") != "" {
		t.Fatal("trivial nonce accepted")
	}
	var valid string
	for nonce := uint64(0); nonce < 1<<24; nonce++ {
		value := token + ":" + strconv.FormatUint(nonce, 10)
		if fnv1a32(value)&(1<<challengeBits-1) == 0 {
			valid = value
			break
		}
	}
	if valid == "" || e.solveChallenge(q, now, valid) != token {
		t.Fatal("valid work rejected")
	}
	parts := strings.Split(valid, ":")
	next := token + ":" + strconv.FormatUint(func() uint64 { n, _ := strconv.ParseUint(parts[1], 10, 64); return n + 1 }(), 10)
	if e.solveChallenge(q, now, next) != "" {
		t.Fatal("wrong nonce accepted")
	}
	post := q
	post.Method = http.MethodPost
	if e.solveChallenge(post, now, valid) != "" {
		t.Fatal("POST accepted")
	}
	other := q
	other.IP = "203.0.113.4"
	if e.solveChallenge(other, now, valid) != "" {
		t.Fatal("proof accepted for another client")
	}
	if e.solveChallenge(q, now.Add(10*time.Minute), valid) != "" {
		t.Fatal("expired proof accepted")
	}
	// 带有效证明 Cookie 的后续请求直接放行。
	q.Headers.Set("Cookie", "zjp_verified="+token)
	if d := e.Evaluate(q, now); d.Code != 0 {
		t.Fatalf("verified browser blocked: %+v", d)
	}
}

func TestMonitorState(t *testing.T) {
	var s monitorState
	h := Health{Configured: true, Ready: true, Worker: WorkerHealth{Online: true}}
	if got := s.observe(h, nil); got != nil {
		t.Fatal("healthy alerted", got)
	}
	bad := h
	bad.Ready = false
	if got := s.observe(bad, nil); got != nil {
		t.Fatal("single failure alerted")
	}
	if got := s.observe(bad, nil); got == nil || *got {
		t.Fatal("second failure not alerted")
	}
	if got := s.observe(bad, nil); got != nil {
		t.Fatal("alert repeated")
	}
	if got := s.observe(h, nil); got == nil || !*got {
		t.Fatal("recovery not notified")
	}
	// 事件丢失立即告警一次，计数重置后再次丢失仍能告警。
	loss := h
	loss.Worker.DroppedEvents = 1
	if got := s.observe(loss, nil); got == nil || *got {
		t.Fatal("event loss not alerted immediately")
	}
	// 下一轮无新增丢失即视为恢复，恢复通知只发一次。
	if got := s.observe(loss, nil); got == nil || !*got {
		t.Fatal("loss recovery not notified")
	}
	if got := s.observe(h, nil); got != nil {
		t.Fatal("recovery repeated")
	}
	reset := h
	if got := s.observe(reset, nil); got != nil {
		t.Fatal("counter reset should not alert")
	}
	lostAgain := h
	lostAgain.Worker.MissedResponses = 1
	if got := s.observe(lostAgain, nil); got == nil || *got {
		t.Fatal("loss after worker restart not alerted")
	}
}

func TestLibraryPacksAndAnalyze(t *testing.T) {
	m, err := New(&pkg.Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if list, err := m.PackList(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	rule := Rule{Name: "one", Action: "deny", Prefix: "/api"}
	pack := RulePack{Name: "orders", Version: 1, Disabled: true, Rules: []Rule{rule}}
	saved, err := m.ImportPack(pack)
	if err != nil || saved.Disabled || saved.Version != 1 {
		t.Fatal(saved, err)
	}
	if _, err = m.ImportPack(pack); err != nil {
		t.Fatal("idempotent import failed", err)
	}
	changed := pack
	changed.Rules = []Rule{{Name: "one", Action: "allow", Prefix: "/api"}}
	if _, err = m.ImportPack(changed); !errors.Is(err, ErrPackVersion) {
		t.Fatal("immutable version overwritten", err)
	}
	for _, invalid := range []RulePack{
		{Name: "bad name", Version: 1, Rules: []Rule{rule}},
		{Name: "empty", Version: 1},
		{Name: "badregex", Version: 1, Rules: []Rule{{Name: "x", Action: "deny", Conditions: []Condition{{"query", "q", "["}}}}},
	} {
		if _, err = m.ImportPack(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid pack accepted: %+v %v", invalid, err)
		}
	}
	next, err := m.NewPackVersion("orders", []Rule{{Name: "two", Action: "deny", Prefix: "/orders"}})
	if err != nil || next.Version != 2 {
		t.Fatal(next, err)
	}
	list, err := m.PackList()
	if err != nil || len(list) != 1 || list[0].Name != "orders" || list[0].Latest != 2 || len(list[0].Versions) != 2 || list[0].Versions[0] != 2 || list[0].Versions[1] != 1 {
		t.Fatal(list, err)
	}
	if _, err = m.NewPackVersion("orders", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("empty update accepted", err)
	}
	if p, err := m.Pack("orders", 2); err != nil || len(p.Rules) != 1 || p.Rules[0].Name != "two" {
		t.Fatal(p, err)
	}

	c := policy()
	now := time.Now().Unix()
	c.Rules = []Rule{
		{Name: "broad", Action: "deny", Prefix: "/api", Priority: 10},
		{Name: "narrow", Action: "deny", Prefix: "/api/orders", Priority: 20},
		{Name: "expired", Action: "deny", Prefix: "/api/orders", Priority: 20, Expires: now - 1},
		{Name: "logger", Action: "log", Prefix: "/api", Priority: 1},
	}
	team := RulePack{Name: "team", Version: 1, Rules: []Rule{{Name: "packed", Action: "deny", Prefix: "/api/orders", Priority: 30}}}
	if _, err = m.ImportPack(team); err != nil {
		t.Fatal(err)
	}
	c.Packs = []RulePack{team}
	conflicts, err := m.Analyze(c)
	if err != nil || len(conflicts) != 2 {
		t.Fatal(conflicts, err)
	}
	if conflicts[0].First != "broad" || conflicts[1].First != "broad" || conflicts[0].Second != "narrow" || conflicts[1].Second != "team@1/packed" || conflicts[0].SamePriority || conflicts[1].SamePriority {
		t.Fatal(conflicts)
	}
	// 发布过同版不同内容时，分析也要给出包版本冲突。
	c.Packs[0].Rules[0].Action = "allow"
	if _, err = m.Analyze(c); !errors.Is(err, ErrPackVersion) {
		t.Fatal("pack conflict ignored", err)
	}
	if _, err = m.Analyze(Config{}); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid policy analyzed", err)
	}
}
