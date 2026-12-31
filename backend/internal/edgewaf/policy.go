// Package edgewaf 是 Nginx 请求阶段的判定服务，与面板 HTTP 服务分进程。
// 策略版本不可变，Nginx worker 随请求传入自己的版本号，重载中两代 worker 各用各的规则。
package edgewaf

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

const Bundled = "4.25.0"

var (
	ErrInvalid = errors.New("invalid policy")
	ErrOffline = errors.New("worker unavailable")
	ErrStale   = errors.New("revision conflict")
	ErrDeploy  = errors.New("deployment failed")
	ErrBundle  = errors.New("invalid ruleset")
	nameOK     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,48}$`)
	siteOK     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)
	pathOK     = regexp.MustCompile(`^/[A-Za-z0-9_./~-]{0,255}$`)
	argOK      = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,80}$`)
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
	Days       int                 `json:"days"`
}

type Profile struct {
	Mode       string   `json:"mode"` // off / observe / block
	Level      int      `json:"level"`
	Threshold  int      `json:"threshold"`
	BodyKB     int      `json:"bodyKB"`
	Files      int      `json:"files"` // -1 不额外限制，0 禁止文件
	FileKB     int      `json:"fileKB"`
	Extensions []string `json:"extensions"`
	Rate       int      `json:"rate"`
	Burst      int      `json:"burst"`
	Adaptive   bool     `json:"adaptive"`
	OnLimit    string   `json:"onLimit"` // log / limit / challenge / ban
	BanSeconds int      `json:"banSeconds"`
	Bundle     string   `json:"bundle"` // 空使用内置，否则为本机管理员安装的包摘要
}

type Route struct {
	Site    string `json:"site"`
	Prefix  string `json:"prefix"`
	Method  string `json:"method"`
	Profile string `json:"profile"`
}

// 例外仅精确到站点、方法、路径、规则和参数，不自动放行整个 URL。
type Exception struct {
	Site   string `json:"site"`
	Path   string `json:"path"`
	Method string `json:"method"`
	Rule   int    `json:"rule"`
	Arg    string `json:"arg"`
}

// 同条规则中的条件为 AND，不同行按优先级顺序匹配。模式为观察时任何动作都只记录。
type Rule struct {
	Name     string `json:"name"`
	Group    string `json:"group"`
	Priority int    `json:"priority"`
	Site     string `json:"site"`
	Prefix   string `json:"prefix"`
	Method   string `json:"method"`
	IPGroup  string `json:"ipGroup"`
	Country  string `json:"country"` // 单个 ISO 3166-1 二位码
	ASN      uint   `json:"asn"`
	Hours    []int  `json:"hours"` // UTC [起点,终点)，允许跨日
	Agent    string `json:"agent"`
	Client   string `json:"client"` // 可选的 UA 特征分类，不作为可信身份
	Action   string `json:"action"` // log / deny / challenge / ban
	Disabled bool   `json:"disabled"`
}

func Defaults() Config {
	p := Profile{Mode: "observe", Level: 1, Threshold: 5, BodyKB: 1024, Files: -1, OnLimit: "limit", Burst: 20, BanSeconds: 300, Extensions: []string{}}
	c := Config{Default: "off", Profiles: map[string]Profile{"standard": p}, Sites: map[string]string{}, Routes: []Route{}, Exceptions: []Exception{}, Rules: []Rule{}, Groups: map[string][]string{}, Days: 90}
	off := p
	off.Mode = "off"
	c.Profiles["off"] = off
	for _, v := range []struct {
		name                              string
		level, threshold, kb, files, rate int
	}{
		{"static", 1, 5, 64, 0, 0}, {"wordpress", 1, 8, 8192, 8, 0}, {"api", 1, 5, 2048, 0, 100},
		{"admin", 2, 5, 1024, 1, 15}, {"files", 1, 8, 16384, 10, 0}, {"shop", 1, 5, 2048, 4, 50}, {"strict", 3, 5, 1024, 0, 10},
	} {
		q := p
		q.Level, q.Threshold, q.BodyKB, q.Files, q.Rate = v.level, v.threshold, v.kb, v.files, v.rate
		c.Profiles[v.name] = q
	}
	return c
}

func (c Config) validate() error {
	// 策略是完整快照，不是局部补丁。拒绝缺失的集合，避免导入时误清空配置或返回不可编辑的 null。
	if c.Sites == nil || c.Routes == nil || c.Groups == nil || c.Rules == nil || c.Exceptions == nil {
		return ErrInvalid
	}
	if c.Days < 1 || c.Days > 365 || len(c.Profiles) > 32 || len(c.Sites) > 4096 || len(c.Routes) > 1024 || len(c.Rules) > 256 || len(c.Exceptions) > 256 {
		return ErrInvalid
	}
	if _, ok := c.Profiles[c.Default]; !ok {
		return ErrInvalid
	}
	for name, p := range c.Profiles {
		if !nameOK.MatchString(name) || (p.Mode != "off" && p.Mode != "block" && p.Mode != "observe") || p.Level < 1 || p.Level > 4 || p.Threshold < 1 || p.Threshold > 100 || p.BodyKB < 1 || p.BodyKB > 16384 || p.FileKB < 0 || p.FileKB > 16384 || p.Files < -1 || p.Files > 256 || p.Rate < 0 || p.Rate > 100000 || p.Burst < 0 || p.Burst > 100000 || p.BanSeconds < 1 || p.BanSeconds > 86400 || len(p.Extensions) > 128 {
			return ErrInvalid
		}
		switch p.OnLimit {
		case "log", "limit", "challenge", "ban":
		default:
			return ErrInvalid
		}
		for _, ext := range p.Extensions {
			if !nameOK.MatchString(ext) {
				return ErrInvalid
			}
		}
		if p.Bundle != "" && !digestOK.MatchString(p.Bundle) {
			return ErrBundle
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
		if !validSite(x.Site) || !pathOK.MatchString(x.Path) || !methodOK.MatchString(x.Method) || !argOK.MatchString(x.Arg) || x.Rule < 910000 || x.Rule >= 949000 {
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
	for _, r := range c.Rules {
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
		case "log", "deny", "challenge", "ban":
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

// 不将任意业务值拼进 SecLang；只允许受限字符集、固定范围的规则编号和参数名。
func (c Config) directives(p Profile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "SecRuleEngine On\nSecAuditEngine Off\nSecResponseBodyAccess Off\nSecRequestBodyLimit %d\nSecRequestBodyInMemoryLimit %d\n", p.BodyKB*1024, min(131072, p.BodyKB*1024))
	fmt.Fprintf(&b, `SecAction "id:11000,phase:1,pass,nolog,setvar:tx.blocking_paranoia_level=%d,setvar:tx.detection_paranoia_level=%d,setvar:tx.inbound_anomaly_score_threshold=%d"`+"\n", p.Level, p.Level, p.Threshold)
	for i, x := range c.Exceptions {
		fmt.Fprintf(&b, `SecRule SERVER_NAME "@streq %s" "id:%d,phase:1,pass,nolog,chain"
SecRule REQUEST_METHOD "@streq %s" "chain"
SecRule REQUEST_FILENAME "@streq %s" "ctl:ruleRemoveTargetById=%d;ARGS:%s"
`, x.Site, 11100+i, x.Method, x.Path, x.Rule, x.Arg)
	}
	return b.String()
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
