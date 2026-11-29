// Package firewall 面板与 Agent 共用的主机防火墙模型、校验与 nftables 脚本生成。
//
// 设计边界：
//   - 面板是规则事实源，Agent 只负责把完整规则集声明式地落到独立表 inet zjpanel；
//   - 叠加模式（overlay）只允许 drop，永远不试图覆盖系统防火墙的拒绝策略；
//   - 托管模式（managed）由面板接管 INPUT 默认策略，必须配合 deadman 与不可变放行；
//   - 规则只支持 IPv4 来源匹配（IPv6 等单独建模后再开放），端口规则对 inet 表双栈生效。
package firewall

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

const (
	ModeOverlay = "overlay"
	ModeManaged = "managed"

	ActionAccept = "accept"
	ActionDrop   = "drop"

	DirInput   = "input"
	DirForward = "forward"

	// DefaultDeadman 应用新规则后等待人工确认的默认秒数。
	DefaultDeadman = 300
	MinDeadman     = 60
	MaxDeadman     = 1800
)

// Policy 主机防火墙策略。overlay 时 DefaultInput 固定 accept，由 Normalize 归一。
type Policy struct {
	Mode           string `json:"mode"`
	DefaultInput   string `json:"defaultInput"` // accept | drop（仅 managed 有效）
	DeadmanSeconds int    `json:"deadmanSeconds"`
	// AllowPrivate 内网来源默认放行：在静态封禁之前插入 RFC1918/CGNAT/链路本地/
	// Docker 网桥与 IPv6 ULA/链路本地的 accept。动态封禁仍排在最前。
	AllowPrivate bool `json:"allowPrivate"`
}

// 内网来源集合。Docker 自定义网络通常落在 172.16.0.0/12；Tailscale/ZeroTier
// 使用 100.64.0.0/10；169.254.0.0/16 覆盖链路本地服务。
var (
	privateCIDRsV4 = []string{"10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"}
	privateCIDRsV6 = []string{"fc00::/7", "fe80::/10"}
)

// Rule 一条面板侧防火墙规则。PortLo/PortHi 为 0 表示不限定端口。
type Rule struct {
	ID        uint   `json:"id,omitempty"`
	Direction string `json:"direction"` // input | forward
	Action    string `json:"action"`    // accept | drop
	Proto     string `json:"proto"`     // any | tcp | udp | tcp/udp
	PortLo    int    `json:"portLo,omitempty"`
	PortHi    int    `json:"portHi,omitempty"`
	Source    string `json:"source,omitempty"` // IPv4 或 CIDR
	Note      string `json:"note,omitempty"`
	Enabled   bool   `json:"enabled"`
	Order     int    `json:"order,omitempty"`
}

// Ban 当前 nftables 封禁集合中的一项（重新生成规则集时需要原样带回去）。
type Ban struct {
	IP               string `json:"ip"`
	RemainingSeconds int    `json:"remainingSeconds,omitempty"`
}

// Options 生成脚本时的宿主上下文。
type Options struct {
	PanelPort int
	SSHPorts  []int
	Bans      []Ban
}

// ManagedState Agent 侧托管状态，随 firewall_status 返回给面板。
type ManagedState struct {
	Revision         int64  `json:"revision"`
	Status           string `json:"status"` // none|pending|confirmed|rolled_back|failed|disabled
	Hash             string `json:"hash,omitempty"`
	Mode             string `json:"mode,omitempty"`
	AppliedAt        string `json:"appliedAt,omitempty"`
	ConfirmedAt      string `json:"confirmedAt,omitempty"`
	ConfirmDeadline  string `json:"confirmDeadline,omitempty"`
	RemainingSeconds int    `json:"remainingSeconds,omitempty"`
	LastError        string `json:"lastError,omitempty"`
	Panic            bool   `json:"panic,omitempty"`
}

// NormalizePolicy 补默认值并做范围钳位；不拒绝非法模式，交给 ValidatePolicy。
func NormalizePolicy(p Policy) Policy {
	switch strings.ToLower(strings.TrimSpace(p.Mode)) {
	case ModeManaged:
		p.Mode = ModeManaged
	default:
		p.Mode = ModeOverlay
	}
	p.DefaultInput = strings.ToLower(strings.TrimSpace(p.DefaultInput))
	if p.Mode == ModeOverlay {
		p.DefaultInput = ActionAccept
	} else if p.DefaultInput != ActionAccept {
		p.DefaultInput = ActionDrop
	}
	if p.DeadmanSeconds == 0 {
		p.DeadmanSeconds = DefaultDeadman
	}
	if p.DeadmanSeconds < MinDeadman {
		p.DeadmanSeconds = MinDeadman
	}
	if p.DeadmanSeconds > MaxDeadman {
		p.DeadmanSeconds = MaxDeadman
	}
	return p
}

// ValidatePolicy 校验归一后的策略。
func ValidatePolicy(p Policy) error {
	p = NormalizePolicy(p)
	if p.Mode != ModeOverlay && p.Mode != ModeManaged {
		return fmt.Errorf("未知防火墙模式: %s", p.Mode)
	}
	if p.DefaultInput != ActionAccept && p.DefaultInput != ActionDrop {
		return fmt.Errorf("默认入站策略只能是 accept 或 drop")
	}
	if p.DeadmanSeconds < MinDeadman || p.DeadmanSeconds > MaxDeadman {
		return fmt.Errorf("确认超时需在 %d~%d 秒之间", MinDeadman, MaxDeadman)
	}
	return nil
}

// NormalizeRule 补默认值、规范化动作/协议/来源。
func NormalizeRule(r Rule) Rule {
	r.Direction = strings.ToLower(strings.TrimSpace(r.Direction))
	if r.Direction == "" {
		r.Direction = DirInput
	}
	r.Action = strings.ToLower(strings.TrimSpace(r.Action))
	r.Proto = strings.ToLower(strings.TrimSpace(r.Proto))
	switch r.Proto {
	case "", "all", "*":
		r.Proto = "any"
	case "tcp,udp", "tcp+udp":
		r.Proto = "tcp/udp"
	}
	r.Source = strings.TrimSpace(r.Source)
	if r.Source != "" {
		if ip := net.ParseIP(r.Source); ip != nil && ip.To4() != nil {
			r.Source = ip.To4().String() + "/32"
		} else if _, ipnet, err := net.ParseCIDR(r.Source); err == nil && ipnet.IP.To4() != nil {
			// 归一为网络地址，避免 192.168.1.5/24 这类带主机位的写法被 nft 拒绝。
			r.Source = ipnet.String()
		}
	}
	if r.PortLo == 0 && r.PortHi > 0 {
		r.PortLo = r.PortHi
	}
	if r.PortHi == 0 && r.PortLo > 0 {
		r.PortHi = r.PortLo
	}
	r.Note = strings.TrimSpace(r.Note)
	if len([]rune(r.Note)) > 120 {
		r.Note = string([]rune(r.Note)[:120])
	}
	return r
}

// ValidateRule 校验归一后的规则；mode 决定是否允许 accept / forward。
func ValidateRule(r Rule, mode string) error {
	r = NormalizeRule(r)
	switch r.Direction {
	case DirInput, DirForward:
	default:
		return fmt.Errorf("未知规则方向: %s", r.Direction)
	}
	if r.Action != ActionAccept && r.Action != ActionDrop {
		return fmt.Errorf("规则动作只能是 accept 或 drop")
	}
	switch r.Proto {
	case "any", "tcp", "udp", "tcp/udp":
	default:
		return fmt.Errorf("未知协议: %s", r.Proto)
	}
	if r.PortLo < 0 || r.PortHi < 0 || r.PortLo > 65535 || r.PortHi > 65535 {
		return fmt.Errorf("端口需在 1~65535 之间")
	}
	if r.PortLo > 0 && r.PortHi < r.PortLo {
		return fmt.Errorf("端口范围起点不能大于终点")
	}
	if r.Source != "" {
		if ip := net.ParseIP(r.Source); ip != nil {
			if ip.To4() == nil {
				return fmt.Errorf("暂只支持 IPv4 来源")
			}
		} else if _, _, err := net.ParseCIDR(r.Source); err != nil {
			return fmt.Errorf("来源地址不合法: %s", r.Source)
		} else if strings.Contains(r.Source, ":") {
			return fmt.Errorf("暂只支持 IPv4 来源")
		}
	}
	if r.Direction == DirForward && r.Action == ActionAccept {
		return fmt.Errorf("v1 转发链只支持封禁规则（转发默认放行）")
	}
	if strings.EqualFold(strings.TrimSpace(mode), ModeOverlay) && r.Action != ActionDrop {
		return fmt.Errorf("叠加模式只能添加封禁规则；放行请在系统防火墙配置，或切换为托管模式")
	}
	return nil
}

// Generate 生成完整的 inet zjpanel 表脚本与哈希。rules 按传入顺序生效。
func Generate(p Policy, rules []Rule, opt Options) (string, string, error) {
	p = NormalizePolicy(p)
	if err := ValidatePolicy(p); err != nil {
		return "", "", err
	}
	enabled := make([]Rule, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		r = NormalizeRule(r)
		if err := ValidateRule(r, p.Mode); err != nil {
			return "", "", fmt.Errorf("规则 %d 不合法: %w", r.ID, err)
		}
		enabled = append(enabled, r)
	}
	sort.SliceStable(enabled, func(i, j int) bool {
		if enabled[i].Order != enabled[j].Order {
			return enabled[i].Order < enabled[j].Order
		}
		return enabled[i].ID < enabled[j].ID
	})

	var b strings.Builder
	b.WriteString("table inet zjpanel {\n")

	// 封禁集合：保留 timeout，重新生成规则集时不会把动态封禁清掉。
	b.WriteString("\tset banned {\n\t\ttype ipv4_addr\n\t\tflags timeout\n")
	bans := validBans(opt.Bans)
	if len(bans) > 0 {
		b.WriteString("\t\telements = { ")
		for i, ban := range bans {
			if i > 0 {
				b.WriteString(", ")
			}
			ttl := ban.RemainingSeconds
			if ttl < 1 {
				ttl = 60
			}
			fmt.Fprintf(&b, "%s timeout %ds", ban.IP, ttl)
		}
		b.WriteString(" }\n")
	}
	b.WriteString("\t}\n\n")

	// ---- input ----
	fmt.Fprintf(&b, "\tchain input {\n\t\ttype filter hook input priority 0; policy %s;\n", p.DefaultInput)
	b.WriteString("\t\tiifname \"lo\" accept\n")
	b.WriteString("\t\tct state invalid drop\n")
	b.WriteString("\t\tip saddr @banned drop\n")
	if p.AllowPrivate {
		// 内网来源默认放行：放在静态封禁之前，封 3306 等端口不会打死 Docker/LAN 访问；
		// 动态封禁（上一行）仍然优先。
		fmt.Fprintf(&b, "\t\tip saddr { %s } accept\n", strings.Join(privateCIDRsV4, ", "))
		fmt.Fprintf(&b, "\t\tip6 saddr { %s } accept\n", strings.Join(privateCIDRsV6, ", "))
	}
	// 不可变放行：动态封禁优先于这里（攻击者仍可被封），但静态规则不能误删管理面。
	b.WriteString("\t\tip protocol icmp accept\n")
	b.WriteString("\t\tmeta l4proto ipv6-icmp accept\n")
	b.WriteString("\t\tudp sport 67 udp dport 68 accept\n")
	if ports := immutablePorts(opt); len(ports) > 0 {
		fmt.Fprintf(&b, "\t\ttcp dport { %s } accept\n", joinInts(ports))
	}
	for _, r := range enabled {
		if r.Direction != DirInput || r.Action != ActionDrop {
			continue
		}
		for _, line := range inputLines(r) {
			fmt.Fprintf(&b, "\t\t%s drop%s\n", line, comment(r.ID))
		}
	}
	b.WriteString("\t\tct state established,related accept\n")
	for _, r := range enabled {
		if r.Direction != DirInput || r.Action != ActionAccept {
			continue
		}
		for _, line := range inputLines(r) {
			fmt.Fprintf(&b, "\t\t%s accept%s\n", line, comment(r.ID))
		}
	}
	b.WriteString("\t}\n\n")

	// ---- forward ----
	// v1 转发链默认放行，只叠加封禁；容器发布端口需用 ct original 匹配 DNAT 前端口。
	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority 0; policy accept;\n")
	b.WriteString("\t\tip saddr @banned drop\n")
	if p.AllowPrivate {
		// 容器 hairpin/跨网络转发同样豁免静态封禁；公开来源仍按规则处理。
		fmt.Fprintf(&b, "\t\tip saddr { %s } accept\n", strings.Join(privateCIDRsV4, ", "))
		fmt.Fprintf(&b, "\t\tip6 saddr { %s } accept\n", strings.Join(privateCIDRsV6, ", "))
	}
	for _, r := range enabled {
		if r.Action != ActionDrop {
			continue
		}
		// 端口封禁自动镜像到转发链：容器发布端口在 INPUT 链看不到，
		// 只写 INPUT 会得到「面板显示已封禁、实际仍可访问」的假象。
		if r.Direction != DirForward && r.PortLo == 0 {
			continue
		}
		for _, line := range forwardLines(r) {
			fmt.Fprintf(&b, "\t\t%s drop%s\n", line, comment(r.ID))
		}
	}
	b.WriteString("\t\tct state established,related accept\n")
	b.WriteString("\t}\n}\n")

	script := b.String()
	sum := sha256.Sum256([]byte(script))
	return script, hex.EncodeToString(sum[:]), nil
}

func validBans(in []Ban) []Ban {
	seen := map[string]bool{}
	out := make([]Ban, 0, len(in))
	for _, ban := range in {
		ip := net.ParseIP(strings.TrimSpace(ban.IP))
		if ip == nil || ip.To4() == nil || seen[ip.To4().String()] {
			continue
		}
		ip4 := ip.To4().String()
		seen[ip4] = true
		out = append(out, Ban{IP: ip4, RemainingSeconds: ban.RemainingSeconds})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

func immutablePorts(opt Options) []int {
	seen := map[int]bool{}
	out := []int{}
	add := func(port int) {
		if port > 0 && port <= 65535 && !seen[port] {
			seen[port] = true
			out = append(out, port)
		}
	}
	for _, port := range opt.SSHPorts {
		add(port)
	}
	add(opt.PanelPort)
	sort.Ints(out)
	return out
}

func joinInts(list []int) string {
	parts := make([]string, 0, len(list))
	for _, n := range list {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, ", ")
}

func comment(id uint) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprintf(" comment \"zjpanel:%d\"", id)
}

// inputLines 生成 INPUT 链上的一条或多条匹配表达式（tcp/udp 双协议端口规则拆两行）。
func inputLines(r Rule) []string {
	src := ""
	if r.Source != "" {
		src = "ip saddr " + r.Source + " "
	}
	if r.PortLo == 0 {
		return []string{strings.TrimSpace(src)}
	}
	port := strconv.Itoa(r.PortLo)
	if r.PortHi > r.PortLo {
		port = fmt.Sprintf("%d-%d", r.PortLo, r.PortHi)
	}
	switch r.Proto {
	case "tcp":
		return []string{src + "tcp dport " + port}
	case "udp":
		return []string{src + "udp dport " + port}
	default: // any / tcp/udp
		return []string{src + "tcp dport " + port, src + "udp dport " + port}
	}
}

// forwardLines 生成 FORWARD 链的封禁表达式。容器发布端口在 DNAT 后 dport 已变成
// 容器内端口，因此必须用 conntrack 原始目的端口匹配，并限定在 DNAT 连接上。
func forwardLines(r Rule) []string {
	src := ""
	if r.Source != "" {
		src = "ip saddr " + r.Source + " "
	}
	if r.PortLo == 0 {
		return []string{strings.TrimSpace(src)}
	}
	port := strconv.Itoa(r.PortLo)
	if r.PortHi > r.PortLo {
		port = fmt.Sprintf("%d-%d", r.PortLo, r.PortHi)
	}
	dnat := "ct status dnat ct original proto-dst " + port
	switch r.Proto {
	case "tcp":
		return []string{src + "meta l4proto tcp " + dnat}
	case "udp":
		return []string{src + "meta l4proto udp " + dnat}
	default:
		return []string{src + dnat}
	}
}
