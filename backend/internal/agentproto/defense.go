package agentproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"
	"time"
)

// DefensePolicy 只包含各平台可序列化的策略。零值的新采集项不改变已部署主机的采集范围。
type DefensePolicy struct {
	Enabled    bool        `json:"enabled"`
	SSH        SSHRules    `json:"ssh"`
	Whitelist  []string    `json:"whitelist"`
	BanPrivate bool        `json:"banPrivate"`
	LoginAudit bool        `json:"loginAudit"`
	Files      bool        `json:"files"`
	Processes  bool        `json:"processes"`
	Watch      []string    `json:"watch"`
	WebRoots   []string    `json:"webRoots"`
	SiteRoots  []string    `json:"siteRoots,omitempty"` // 只由面板按主机派生，不进入策略模板
	Exceptions []Exception      `json:"exceptions"`
	Honeypot   *HoneypotPolicy  `json:"honeypot,omitempty"`
	Revision   uint             `json:"revision,omitempty"`
}

type Exception struct {
	IP    string    `json:"ip"`
	Until time.Time `json:"until"`
}

type SSHRules struct {
	WindowSecs int      `json:"windowSecs"`
	MaxFails   int      `json:"maxFails"`
	BanSeconds int      `json:"banSeconds"`
	AutoBan    bool     `json:"autoBan"`
	Ladder     []int    `json:"ladder"`  // 24 小时内再次触发使用的各档秒数
	Hours      []int    `json:"hours"`   // 常用登录时段，主机当地小时；空 = 不判断
	Trusted    []string `json:"trusted"` // 仅标记常用登录地址，不免封
}

func DefaultDefensePolicy() DefensePolicy {
	return DefensePolicy{Enabled: true, SSH: SSHRules{WindowSecs: 600, MaxFails: 10, BanSeconds: 3600, AutoBan: true}}
}

func (p DefensePolicy) Hash() string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func normalizeEntries(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range list {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			out = append(out, v)
			seen[v] = true
		}
	}
	return out
}

func validSource(s string) bool {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Zone() == ""
	}
	_, err := netip.ParsePrefix(s)
	return err == nil
}

// Normalize 两端使用相同的边界和规范化顺序。拒绝无效地址，不能静默丢失管理白名单。
func (p *DefensePolicy) Normalize() error {
	p.SSH.WindowSecs = max(60, min(86400, p.SSH.WindowSecs))
	p.SSH.MaxFails = max(3, min(1000, p.SSH.MaxFails))
	p.SSH.BanSeconds = max(60, min(604800, p.SSH.BanSeconds))
	p.Whitelist = normalizeEntries(p.Whitelist)
	p.SSH.Trusted = normalizeEntries(p.SSH.Trusted)
	p.Watch = normalizeEntries(p.Watch)
	p.WebRoots = normalizeEntries(p.WebRoots)
	p.SiteRoots = normalizeEntries(p.SiteRoots)
	if len(p.Whitelist)+len(p.SSH.Trusted)+len(p.Exceptions) > 512 || len(p.Watch)+len(p.WebRoots) > 128 || len(p.SSH.Ladder) > 8 || len(p.SSH.Hours) > 24 {
		return fmt.Errorf("policy.limit")
	}
	for _, list := range [][]string{p.Whitelist, p.SSH.Trusted} {
		for _, ip := range list {
			if !validSource(ip) {
				return fmt.Errorf("policy.address: %s", ip)
			}
		}
	}
	for _, e := range p.Exceptions {
		if !validSource(e.IP) || e.Until.IsZero() {
			return fmt.Errorf("policy.exception: %s", e.IP)
		}
	}
	for _, list := range [][]string{p.Watch, p.WebRoots, p.SiteRoots} {
		for _, s := range list {
			if len(s) > 1024 || !path.IsAbs(s) || path.Clean(s) != s || s == "/" || strings.ContainsAny(s, "\x00\r\n") {
				return fmt.Errorf("policy.path: %s", s)
			}
			for _, fs := range []string{"/sys", "/dev", "/proc"} {
				if s == fs || strings.HasPrefix(s, fs+"/") {
					return fmt.Errorf("policy.path: %s", s)
				}
			}
		}
	}
	prev := p.SSH.BanSeconds
	for _, n := range p.SSH.Ladder {
		if n < prev || n > 604800 {
			return fmt.Errorf("policy.ladder")
		}
		prev = n
	}
	for _, n := range p.SSH.Hours {
		if n < 0 || n > 23 {
			return fmt.Errorf("policy.hours")
		}
	}
	p.SSH.Hours = slices.Clone(p.SSH.Hours)
	slices.Sort(p.SSH.Hours)
	p.SSH.Hours = slices.Compact(p.SSH.Hours)
	if p.Honeypot != nil {
		if err := p.Honeypot.Normalize(); err != nil {
			return err
		}
	}
	return nil
}

type DefenseHealth struct {
	Enabled   bool          `json:"enabled"`
	Revision  uint          `json:"revision"`
	Hash      string        `json:"hash"`
	Persisted bool          `json:"persisted"`
	Source    string        `json:"source"`
	LogStatus string        `json:"logStatus"`
	LastRead  int64         `json:"lastRead"`
	BanStatus string        `json:"banStatus"`
	Files     MonitorStatus `json:"files"`
	Processes MonitorStatus `json:"processes"`
	Backlog   int           `json:"backlog"`
	Lost      uint64        `json:"lost"`
	Error     string        `json:"error,omitempty"`
	Scan      *ScanCoverage `json:"scan,omitempty"`
	Honeypot  *HoneypotStatus `json:"honeypot,omitempty"`
}

type MonitorStatus struct {
	State   string `json:"state"`
	Checked int    `json:"checked"`
	Failed  int    `json:"failed"`
	Time    int64  `json:"time"`
}

type ScanCoverage struct {
	Roots      int  `json:"roots"`
	Visited    int  `json:"visited"`
	Checked    int  `json:"checked"`
	Skipped    int  `json:"skipped"`
	Unreadable int  `json:"unreadable"`
	Cached     int  `json:"cached"`
	Truncated  bool `json:"truncated"`
	Running    bool `json:"running"`
}

// Finding 单条检查结果。ID 是稳定规则 ID；Name/Advice 由面板按请求语言渲染，Agent 不填充。
type Finding struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Value    string `json:"value"`
	Risk     string `json:"risk"`
	Advice   string `json:"advice,omitempty"`
	Expected string `json:"expected,omitempty"`
	Source   string `json:"source,omitempty"`
	Digest   string `json:"digest,omitempty"`
	Fix      string `json:"fix,omitempty"`
	Access   string `json:"access,omitempty"`
}

type AuditResult struct {
	Findings  []Finding     `json:"findings"`
	CheckedAt time.Time     `json:"checkedAt"`
	Coverage  *ScanCoverage `json:"coverage,omitempty"`
	State     string        `json:"state"`
	Platform  string        `json:"platform,omitempty"`
}

// 风险与覆盖率独立：部分检查里仍可能有明确的高危证据。
func (r *AuditResult) Assess() {
	known, missing, na := 0, 0, 0
	for _, f := range r.Findings {
		switch f.Risk {
		case "ok", "warn", "critical", "info":
			known++
		case "na":
			na++
		default:
			missing++
		}
	}
	switch {
	case known == 0 && missing == 0 && na > 0:
		r.State = "na"
	case known == 0:
		r.State = "unknown"
	case missing > 0:
		r.State = "partial"
	default:
		r.State = "complete"
	}
	if c := r.Coverage; c != nil {
		if c.Checked == 0 {
			r.State = "unknown"
		} else if c.Truncated || c.Unreadable > 0 || c.Skipped > 0 {
			r.State = "partial"
		}
	}
}
