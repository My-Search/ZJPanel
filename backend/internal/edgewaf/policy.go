// Package edgewaf 是 Nginx 请求阶段的判定服务，与面板 HTTP 服务分进程。
// 策略版本不可变，Nginx worker 随请求传入自己的版本号，重载中两代 worker 各用各的规则。
package edgewaf

import (
	"errors"
	"net/netip"
	"regexp"
	"sort"
	"strings"

	"zjpanel/backend/internal/wafdetect"
)

var (
	ErrInvalid = errors.New("invalid policy")
	ErrOffline = errors.New("worker unavailable")
	ErrStale   = errors.New("revision conflict")
	ErrDeploy  = errors.New("deployment failed")
	nameOK     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,48}$`)
	siteOK     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)
	pathOK     = regexp.MustCompile(`^/[A-Za-z0-9_./~-]{0,255}$`)
	mimeOK     = regexp.MustCompile(`^[a-z0-9.+_-]+/[a-z0-9.+_-]+$`)
	methodOK   = regexp.MustCompile(`^[A-Z]{3,16}$`)
)

type Config struct {
	Default    string              `json:"default"`
	Profiles   map[string]Profile  `json:"profiles"`
	Sites      map[string]string   `json:"sites"`
	Routes     []Route             `json:"routes"`
	Exceptions []Exception         `json:"exceptions"`
	Groups     map[string][]string `json:"groups"`
	Rules      []Rule              `json:"rules"`
	Packs      []RulePack          `json:"packs,omitempty"`
}

type Profile struct {
	ParseMode       string         `json:"parseMode"` // 规范化歧义、未读正文：off、observe、block
	RiskThreshold   int            `json:"riskThreshold,omitempty"`
	RiskAction      string         `json:"riskAction,omitempty"`
	BotAction       string         `json:"botAction,omitempty"`
	TrustedCrawlers string         `json:"trustedCrawlers,omitempty"` // 管理员核实的爬虫来源 IP 组
	Reputation      string         `json:"reputation,omitempty"`      // 本地不良来源 IP 组
	SessionCookie   string         `json:"sessionCookie,omitempty"`
	BotMinSignals   int            `json:"botMinSignals,omitempty"` // 触发行为处置所需独立信号数，默认 2
	BotWindow       int            `json:"botWindow,omitempty"`     // 行为统计窗口秒数，默认 10
	BotVelocity     int            `json:"botVelocity,omitempty"`   // 窗口内请求数阈值，默认 40
	BotProbes       int            `json:"botProbes,omitempty"`     // 窗口内不同探测目标阈值，默认 4
	BotSessions     int            `json:"botSessions,omitempty"`   // 窗口内不同会话阈值，默认 5
	UserRate        int            `json:"userRate,omitempty"`
	UserHeader      string         `json:"userHeader,omitempty"`
	IdentityPeers   string         `json:"identityPeers,omitempty"` // 认证代理直连地址组，不是还原后的客户端地址
	ResponseHeaders bool           `json:"responseHeaders,omitempty"`
	ResponseKB      int            `json:"responseKB,omitempty"`
	ResponseMIME    []string       `json:"responseMIME,omitempty"`
	Inspection      string         `json:"inspection"`              // 扩展内容检测上限：off、observe、block
	BudgetMS        int            `json:"budgetMS,omitempty"`      // 判定软预算，耗尽按 TimeoutMode 处理
	FailOpen        bool           `json:"failOpen,omitempty"`      // 兼容旧快照，实际超时处置以 TimeoutMode 为准
	BodyLimitMode   string         `json:"bodyLimitMode,omitempty"` // 正文/解压上限：off（默认）、observe、block
	TimeoutMode     string         `json:"timeoutMode,omitempty"`   // 判定超时与资源预算：off（默认）、observe、block
	ScopeRate       int            `json:"scopeRate,omitempty"`
	MaxConcurrent   int            `json:"maxConcurrent,omitempty"`
	MaxPerIP        int            `json:"maxPerIP,omitempty"`
	MimeTypes       []string       `json:"mimeTypes,omitempty"`
	RuleModes       map[int]string `json:"ruleModes,omitempty"` // 只允许降级，不得提升弱信号

	Mode       string   `json:"mode"` // off / observe / block
	BodyKB     int      `json:"bodyKB"`
	Files      int      `json:"files"` // -1 不额外限制，0 禁止文件
	FileKB     int      `json:"fileKB"`
	Extensions []string `json:"extensions"`
	Rate       int      `json:"rate"`
	Burst      int      `json:"burst"`
	Adaptive   bool     `json:"adaptive"`
	OnLimit    string   `json:"onLimit"` // log / limit / challenge / ban
	BanSeconds int      `json:"banSeconds"`
}

type Route struct {
	Site    string `json:"site"`
	Prefix  string `json:"prefix"`
	Method  string `json:"method"`
	Profile string `json:"profile"`
}

// 例外仅精确到站点、方法、路径、规则和参数，不自动放行整个 URL。
type Exception = wafdetect.Exception

// 同条规则中的条件为 AND，不同行按优先级顺序匹配。模式为观察时任何动作都只记录。
type Condition struct {
	Location string `json:"location"`
	Name     string `json:"name"`
	Pattern  string `json:"pattern"`
}

type Rule struct {
	Conditions []Condition `json:"conditions,omitempty"`
	Name       string      `json:"name"`
	Group      string      `json:"group"`
	Priority   int         `json:"priority"`
	Site       string      `json:"site"`
	Prefix     string      `json:"prefix"`
	Method     string      `json:"method"`
	IPGroup    string      `json:"ipGroup"`
	Country    string      `json:"country"` // 单个 ISO 3166-1 二位码
	ASN        uint        `json:"asn"`
	Hours      []int       `json:"hours"` // UTC [起点,终点)，允许跨日
	Agent      string      `json:"agent"`
	Client     string      `json:"client"` // 可选的 UA 特征分类，不作为可信身份
	Action     string      `json:"action"`
	Expires    int64       `json:"expires,omitempty"`
	Severity   string      `json:"severity,omitempty"`
	Disabled   bool        `json:"disabled"`
}

// 默认识别项动作：精确特征默认拦截（弱信号仍由证据层强制观察），易误报的启发式项默认观察。
func defaultRuleModes() map[int]string {
	return map[int]string{
		RuleDangerousMethod: "observe", RulePathTraversal: "block", RuleSensitivePath: "block",
		RuleSQLi: "block", RuleXSS: "block", RuleRCE: "block", RuleLFI: "block", RuleWebshell: "block",
		wafdetect.RFI: "observe", wafdetect.SSRF: "observe", wafdetect.XXE: "observe", wafdetect.SSTI: "observe",
		wafdetect.LDAP: "observe", wafdetect.XPath: "observe",
		wafdetect.NoSQL: "observe", wafdetect.Protocol: "observe", wafdetect.Upload: "observe",
	}
}

func (p Profile) bodyLimitMode() string {
	if p.BodyLimitMode == "" {
		return "off"
	}
	return p.BodyLimitMode
}

func (p Profile) timeoutMode() string {
	if p.TimeoutMode == "" {
		return "off"
	}
	return p.TimeoutMode
}

func dispositionModeOK(s string) bool {
	return s == "" || s == "off" || s == "observe" || s == "block"
}

func Defaults() Config {
	p := Profile{ParseMode: "observe", Inspection: "off", Mode: "observe", BodyKB: 1024, Files: -1, OnLimit: "limit", Burst: 20, BanSeconds: 300, Extensions: []string{}, RuleModes: defaultRuleModes(), FailOpen: true, BodyLimitMode: "off", TimeoutMode: "off"}
	c := Config{Default: "off", Profiles: map[string]Profile{"standard": p}, Sites: map[string]string{}, Routes: []Route{}, Exceptions: []Exception{}, Rules: []Rule{}, Groups: map[string][]string{}}
	off := p
	off.Mode = "off"
	rules := defaultRuleModes()
	off.RuleModes = rules
	c.Profiles["off"] = off
	return c
}

func (c Config) validate() error {
	// 策略是完整快照，不是局部补丁。拒绝缺失的集合，避免导入时误清空配置或返回不可编辑的 null。
	if c.Sites == nil || c.Routes == nil || c.Groups == nil || c.Rules == nil || c.Exceptions == nil {
		return ErrInvalid
	}
	if len(c.Profiles) > 256 || len(c.Sites) > 4096 || len(c.Routes) > 1024 || len(c.Rules) > 256 || len(c.Exceptions) > 256 {
		return ErrInvalid
	}
	if _, ok := c.Profiles[c.Default]; !ok {
		return ErrInvalid
	}
	for name, p := range c.Profiles {
		if !nameOK.MatchString(name) || (p.Mode != "off" && p.Mode != "block" && p.Mode != "observe") || p.BodyKB < 1 || p.BodyKB > 16384 || p.FileKB < 0 || p.FileKB > 16384 || p.Files < -1 || p.Files > 256 || p.Rate < 0 || p.Rate > 100000 || p.Burst < 0 || p.Burst > 100000 || p.BanSeconds < 1 || p.BanSeconds > 86400 || len(p.Extensions) > 128 {
			return ErrInvalid
		}
		if p.Inspection != "off" && p.Inspection != "observe" && p.Inspection != "block" {
			return ErrInvalid
		}
		if !dispositionModeOK(p.BodyLimitMode) || !dispositionModeOK(p.TimeoutMode) {
			return ErrInvalid
		}
		if p.BudgetMS < 0 || p.BudgetMS > 1000 || p.MaxConcurrent < 0 || p.MaxConcurrent > 65535 || p.MaxPerIP < 0 || p.MaxPerIP > 65535 || p.ScopeRate < 0 || p.ScopeRate > 100000 || len(p.MimeTypes) > 64 {
			return ErrInvalid
		}
		for _, m := range p.MimeTypes {
			if !mimeOK.MatchString(m) {
				return ErrInvalid
			}
		}
		for id, mode := range p.RuleModes {
			if !knownRule(id) || (mode != "off" && mode != "observe" && mode != "block") {
				return ErrInvalid
			}
		}
		if !c.validProtection(p) {
			return ErrInvalid
		}
		switch p.OnLimit {
		case "log", "limit", "challenge", "captcha", "ban":
		default:
			return ErrInvalid
		}
		for _, ext := range p.Extensions {
			if !nameOK.MatchString(ext) {
				return ErrInvalid
			}
		}
	}
	validSite := func(s string) bool {
		return siteOK.MatchString(s) && s == strings.ToLower(s) && s != "default" && s != "hostnames" && s != "include" && s != "volatile"
	}
	for s, n := range c.Sites {
		if !validSite(s) || c.Profiles[n].Mode == "" {
			return ErrInvalid
		}
	}
	seen := map[string]bool{}
	for _, r := range c.Routes {
		key := r.Site + "|" + r.Method + "|" + r.Prefix
		if seen[key] || !validSite(r.Site) || !pathOK.MatchString(r.Prefix) || r.Method != "" && !methodOK.MatchString(r.Method) || c.Profiles[r.Profile].Mode == "" {
			return ErrInvalid
		}
		seen[key] = true
	}
	for _, x := range c.Exceptions {
		if x.Expires < 0 || x.Expires > 253402300799 || !fieldLocation(x.Location) || !validSite(x.Site) || !pathOK.MatchString(x.Path) || !methodOK.MatchString(x.Method) || x.Arg == "" || !wafdetect.ValidFieldName(x.Arg) || !knownRule(x.Rule) {
			return ErrInvalid
		}
	}
	for key, ips := range c.Groups {
		if !nameOK.MatchString(key) || len(ips) == 0 || len(ips) > 4096 {
			return ErrInvalid
		}
		for _, ip := range ips {
			if _, err := prefix(ip); err != nil {
				return ErrInvalid
			}
		}
	}
	if !c.validPacks() {
		return ErrInvalid
	}
	conditions := 0
	for _, entry := range c.ruleEntries(true) {
		r := entry.Rule
		if r.Expires < 0 || r.Expires > 253402300799 || (r.Severity != "" && r.Severity != "low" && r.Severity != "medium" && r.Severity != "high") {
			return ErrInvalid
		}
		conditions += len(r.Conditions)
		if len(r.Conditions) > 8 || conditions > 128 {
			return ErrInvalid
		}
		for _, cond := range r.Conditions {
			if !fieldLocation(cond.Location) || !wafdetect.ValidFieldName(cond.Name) || cond.Location != "text" && cond.Name == "" || len(cond.Pattern) > 512 || cond.Pattern == "" {
				return ErrInvalid
			}
			if _, err := regexp.Compile(cond.Pattern); err != nil {
				return ErrInvalid
			}
		}
		if r.Name == "" || len(r.Name) > 128 || len(r.Group) > 64 || r.Site != "" && !validSite(r.Site) || r.Method != "" && !methodOK.MatchString(r.Method) || r.Prefix != "" && !pathOK.MatchString(r.Prefix) || r.IPGroup != "" && len(c.Groups[r.IPGroup]) == 0 || len(r.Agent) > 512 {
			return ErrInvalid
		}
		if r.Country != "" && (len(r.Country) != 2 || r.Country[0] < 'A' || r.Country[0] > 'Z' || r.Country[1] < 'A' || r.Country[1] > 'Z') {
			return ErrInvalid
		}
		if r.ASN > 4294967295 {
			return ErrInvalid
		}
		if len(r.Hours) > 0 && (len(r.Hours) != 2 || r.Hours[0] < 0 || r.Hours[0] > 23 || r.Hours[1] < 0 || r.Hours[1] > 24 || r.Hours[0] == r.Hours[1]) {
			return ErrInvalid
		}
		if _, err := regexp.Compile(r.Agent); err != nil {
			return ErrInvalid
		}
		switch r.Client {
		case "", "empty", "crawler", "automation":
		default:
			return ErrInvalid
		}
		switch r.Action {
		case "log", "allow", "deny", "challenge", "captcha", "limit", "ban":
		default:
			return ErrInvalid
		}
	}
	return nil
}

func prefix(s string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	return netip.ParsePrefix(s)
}

func (c Config) resolve(site, path, method string) (string, string) {
	name := c.Default
	if override, ok := c.Sites[site]; ok {
		name = override
	}
	best, scope := -1, ""
	for _, r := range c.Routes {
		if r.Site != site || r.Method != "" && r.Method != method || !strings.HasPrefix(path, r.Prefix) {
			continue
		}
		rank := r.rank()
		if rank > best {
			best, name, scope = rank, r.Profile, r.Prefix+"|"+r.Method
		}
	}
	return name, scope
}

// 同一优先级同时用于 Nginx 离线分流和在线引擎。长前缀优先，同长度具体方法优先。
func (r Route) rank() int {
	n := 2 * len(r.Prefix)
	if r.Method != "" {
		n++
	}
	return n
}

func (c Config) activeProfiles() []string {
	names := map[string]bool{c.Default: true}
	for _, name := range c.Sites {
		names[name] = true
	}
	for _, r := range c.Routes {
		names[r.Profile] = true
	}
	var out []string
	for name := range names {
		if c.Profiles[name].Mode != "off" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func fieldLocation(loc string) bool {
	switch loc {
	case "header", "cookie", "query", "form", "json", "xml", "multipart", "text":
		return true
	}
	return false
}
func (p Profile) enhanced() bool { return p.Inspection == "block" || p.Inspection == "observe" }
