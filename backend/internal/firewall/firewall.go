// Package firewall 面板与 Agent 共用的主机防火墙模型、校验与 nftables 脚本生成。
//
// v1.0.65 起的单一模型：
//   - 只有一个总开关 Enabled：true = 公网入站默认拒绝（仅放行白名单端口与动态黑名单拦截）；
//     false = 不设置端口门禁，仅保留 ban_v4/ban_v6 动态封禁（WAF/SSH 防御持续有效）。
//   - 内部链路结构性天然放行（回环 / Docker 网桥 / 私网 RFC1918 / CGNAT / IPv6 ULA），
//     不存在「内网放行」开关，从根上消除模式切换造成的状态撕裂。
//   - FORWARD 链使用 priority -5 抢在 Docker 之前，公网访问容器映射端口按 DNAT
//     前的原始目标端口（ct original proto-dst）匹配白名单。该表达式是硬性要求：
//     旧内核不认识时直接拒绝启用，绝不降级成按容器端口匹配（那会把任意公网
//     端口映射到 80/443 的容器误放出去）。
package firewall

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	// StatusDisabled 未开启前置防火墙（或应急停用后），仅动态封禁生效。
	StatusDisabled = "disabled"
	// StatusPending 新规则已下发，等待规则核验与确认（超时自动回滚）。
	StatusPending = "pending_confirm"
	// StatusActive 已确认生效。
	StatusActive = "active"
	// StatusRolledBack 超时/手动回滚后的状态。
	StatusRolledBack = "rolled_back"
	// StatusFailed 应用失败。
	StatusFailed = "failed"
	// StatusNone Agent 尚无任何本地面板规则状态（可能刚安装/升级）。
	StatusNone = "none"

	// DefaultConfirmTimeout 未确认自动回滚的默认秒数。
	DefaultConfirmTimeout = 180
	MinConfirmTimeout     = 60
	MaxConfirmTimeout     = 1800

	// ProtoTCP / ProtoUDP / ProtoBoth 白名单规则协议。
	ProtoTCP  = "tcp"
	ProtoUDP  = "udp"
	ProtoBoth = "both"
)

// 私有地址段：内部通信天然放行。Docker 自定义网络通常落在 172.16.0.0/12；
// Tailscale/ZeroTier 使用 100.64.0.0/10；169.254.0.0/16 覆盖链路本地。
var (
	PrivateCIDRsV4 = []string{"10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"}
	PrivateCIDRsV6 = []string{"fc00::/7", "fe80::/10"}
)

// 结构性天然放行的接口（支持 nft 通配符写法）。
var DirectInterfaces = []string{"docker0", "br-*", "veth*", "wg*", "tailscale*", "zt*"}

// Policy 前置云防火墙策略（单一布尔开关，无模式切换）。
type Policy struct {
	Settings          Settings `json:"settings"`
	Enabled           bool     `json:"enabled"`
	ConfirmTimeoutSec int      `json:"confirmTimeoutSec"`
}

// Rule 公网入站白名单规则。
type Rule struct {
	ID         uint   `json:"id,omitempty"`
	Proto      string `json:"protocol"`        // tcp | udp | both
	PortSpec   string `json:"portSpec"`        // 单端口 "80" 或端口段 "8000-8010"；空 = 所有端口（需限定来源）
	SourceCIDR string `json:"sourceCidr"`      // 空 = 所有公网来源；否则一个或多个 IP/CIDR（逗号/空白分隔，IPv4/IPv6）
	Comment    string `json:"comment"`         // 备注
	Enabled    bool   `json:"enabled"`         //
	Order      int    `json:"order,omitempty"` // 小者优先
}

// Ban 当前 nftables 封禁集合中的一项。
type Ban struct {
	IP      string `json:"ip"`
	Expires string `json:"expires,omitempty"`
}

// Options 生成脚本时的宿主上下文。
type Options struct {
	PanelPort        int    // 面板监听端口
	IncludePanelPort bool   // 本机或同机 Agent 在管理策略中纳入面板端口
	SSHPorts         []int  // 探测到的 SSH 端口（22 始终保留）
	WanInterface     string // 默认公网网卡；非空时启用防私网源 IP 欺骗
}

// Result 生成结果。
type Result struct {
	Script            string `json:"-"`
	Hash              string `json:"hash"`
	AllowTCP          []int  `json:"allowTcp"`
	AllowUDP          []int  `json:"allowUdp"`
	ProtectedTCPPorts []int  `json:"protectedTcpPorts"`
}

// ManagedState Agent 侧托管状态，随 firewall_status 返回给面板。
type ManagedState struct {
	Revision         int64  `json:"revision"`
	AppliedRevision  int64  `json:"appliedRevision"`
	Status           string `json:"status"`
	Enabled          bool   `json:"enabled"`
	Hash             string `json:"hash,omitempty"`
	AppliedAt        string `json:"appliedAt,omitempty"`
	ConfirmedAt      string `json:"confirmedAt,omitempty"`
	ConfirmDeadline  string `json:"confirmDeadline,omitempty"`
	RemainingSeconds int    `json:"remainingSeconds,omitempty"`
	LastError        string `json:"lastError,omitempty"`
	Panic            bool   `json:"panic,omitempty"`
	ProtectedTCP     []int  `json:"protectedTcpPorts,omitempty"`
	ProtectedKnown   bool   `json:"protectedKnown"`         // 旧快照只有当前探测值，不能视作已应用端口
	ProtocolScoped   bool   `json:"protocolScoped"`         // 快照的 DNAT 通用规则已逐协议约束
	PreviousHash     string `json:"previousHash,omitempty"` // 原地迁移旧快照前的哈希
}

// AntiSpoofInfo 公网网卡防私网源 IP 欺骗的探测结果（只读展示）。
type AntiSpoofInfo struct {
	Enabled   bool   `json:"enabled"`
	Interface string `json:"interface,omitempty"`
	Mode      string `json:"mode"` // filter | vpc
}

// NormalizePolicy 补默认值并钳位确认超时。
func NormalizePolicy(p Policy) Policy {
	if p.ConfirmTimeoutSec == 0 {
		p.ConfirmTimeoutSec = DefaultConfirmTimeout
	}
	if p.ConfirmTimeoutSec < MinConfirmTimeout {
		p.ConfirmTimeoutSec = MinConfirmTimeout
	}
	if p.ConfirmTimeoutSec > MaxConfirmTimeout {
		p.ConfirmTimeoutSec = MaxConfirmTimeout
	}
	return p
}

// ValidatePolicy 校验归一后的策略。
func ValidatePolicy(p Policy) error {
	p = NormalizePolicy(p)
	if p.ConfirmTimeoutSec < MinConfirmTimeout || p.ConfirmTimeoutSec > MaxConfirmTimeout {
		return fmt.Errorf("确认超时需在 %d~%d 秒之间", MinConfirmTimeout, MaxConfirmTimeout)
	}
	return nil
}

// NormalizeRule 规范化协议、端口段、来源与备注。
func NormalizeRule(r Rule) Rule {
	r.Proto = strings.ToLower(strings.TrimSpace(r.Proto))
	switch r.Proto {
	case "tcp/udp", "tcp+udp", "all", "*":
		r.Proto = ProtoBoth
	case "":
		r.Proto = ProtoTCP
	}
	r.PortSpec = strings.TrimSpace(r.PortSpec)
	if lo, hi, err := ParsePortSpec(r.PortSpec); err == nil {
		r.PortSpec = FormatPortSpec(lo, hi)
	}
	r.SourceCIDR = strings.TrimSpace(r.SourceCIDR)
	if list, err := SplitSources(r.SourceCIDR); err == nil && len(list) > 0 {
		r.SourceCIDR = strings.Join(list, ", ")
	}
	r.Comment = strings.TrimSpace(r.Comment)
	if len([]rune(r.Comment)) > 120 {
		r.Comment = string([]rune(r.Comment)[:120])
	}
	return r
}

// ValidateRule 校验归一后的白名单规则。
func ValidateRule(r Rule) error {
	r = NormalizeRule(r)
	switch r.Proto {
	case ProtoTCP, ProtoUDP, ProtoBoth:
	default:
		return fmt.Errorf("未知协议: %s", r.Proto)
	}
	if _, _, err := ParsePortSpec(r.PortSpec); err != nil {
		return err
	}
	if r.PortSpec == "" && r.SourceCIDR == "" {
		return fmt.Errorf("开放所有端口时必须限定来源 IP/CIDR")
	}
	sources, err := SplitSources(r.SourceCIDR)
	if err != nil {
		return err
	}
	if strings.TrimSpace(r.SourceCIDR) != "" && len(sources) == 0 {
		return fmt.Errorf("来源地址不合法: 未包含有效 IP/CIDR")
	}
	return nil
}

// SplitSources 拆分并规范化来源地址：支持逗号、分号、空白分隔，兼容从
// Nginx `allow 1.2.3.0/24;` 列表直接粘贴；IPv4 单地址不带 /32，CIDR 归一为网络地址。
func SplitSources(spec string) ([]string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	out := make([]string, 0, 32)
	seen := map[string]bool{}
	for _, line := range strings.Split(spec, "\n") {
		// 支持整段粘贴时携带 `# IPv6` 之类的注释行。
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		for _, p := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ';' || unicode.IsSpace(r)
		}) {
			p = strings.TrimSpace(p)
			if p == "" || strings.EqualFold(p, "allow") || strings.EqualFold(p, "deny") {
				continue
			}
			normalized, err := normalizeSource(p)
			if err != nil {
				return nil, err
			}
			if seen[normalized] {
				continue
			}
			seen[normalized] = true
			out = append(out, normalized)
		}
	}
	sort.Strings(out)
	return out, nil
}

func normalizeSource(raw string) (string, error) {
	if ip := net.ParseIP(raw); ip != nil {
		if ip.To4() != nil {
			return ip.To4().String(), nil
		}
		return ip.String(), nil
	}
	if _, ipnet, err := net.ParseCIDR(raw); err == nil {
		if ones, bits := ipnet.Mask.Size(); ones == bits {
			return ipnet.IP.String(), nil
		}
		// 归一为网络地址，避免 192.168.1.5/24 这类带主机位的写法被 nft 拒绝。
		return ipnet.String(), nil
	}
	return "", fmt.Errorf("来源地址不合法: %s", raw)
}

// ParsePortSpec 解析 "80" / "8000-8010"；空字符串返回 0,0,nil（表示所有端口）。
func ParsePortSpec(spec string) (int, int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0, 0, nil
	}
	if strings.Contains(spec, ",") {
		return 0, 0, fmt.Errorf("端口段只支持单个端口或起止范围（如 8000-8010）")
	}
	parts := strings.SplitN(spec, "-", 2)
	lo, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || lo < 1 || lo > 65535 {
		return 0, 0, fmt.Errorf("端口需在 1~65535 之间: %s", spec)
	}
	hi := lo
	if len(parts) == 2 {
		hi, err = strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || hi < 1 || hi > 65535 {
			return 0, 0, fmt.Errorf("端口需在 1~65535 之间: %s", spec)
		}
		if hi < lo {
			return 0, 0, fmt.Errorf("端口范围起点不能大于终点: %s", spec)
		}
	}
	return lo, hi, nil
}

// FormatPortSpec 把起止端口格式化为 nft 可用的端口段。
func FormatPortSpec(lo, hi int) string {
	if lo <= 0 {
		return ""
	}
	if hi > lo {
		return fmt.Sprintf("%d-%d", lo, hi)
	}
	return strconv.Itoa(lo)
}

// Generate 生成完整的 inet zjpanel 表脚本与哈希。
func Generate(p Policy, rules []Rule, opt Options) (Result, error) {
	p = NormalizePolicy(p)
	if err := ValidatePolicy(p); err != nil {
		return Result{}, err
	}

	enabled := make([]Rule, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		r = NormalizeRule(r)
		if err := ValidateRule(r); err != nil {
			return Result{}, fmt.Errorf("规则 %d 不合法: %w", r.ID, err)
		}
		enabled = append(enabled, r)
	}
	sort.SliceStable(enabled, func(i, j int) bool {
		if enabled[i].Order != enabled[j].Order {
			return enabled[i].Order < enabled[j].Order
		}
		return enabled[i].ID < enabled[j].ID
	})

	settings, err := p.Settings.Normalize()
	if err != nil {
		return Result{}, err
	}
	if !p.Enabled {
		protected := ProtectedTCPPorts(opt.PanelPort, opt.IncludePanelPort, opt.SSHPorts)
		script := disabledScript()
		return Result{Script: script, Hash: hashScript(script), ProtectedTCPPorts: protected}, nil
	}

	protected, err := managementPorts(opt, settings)
	if err != nil {
		return Result{}, err
	}
	tcpPorts, tcpSpecs := publicPorts(ProtoTCP, protected, enabled)
	udpPorts, udpSpecs := publicPorts(ProtoUDP, nil, enabled)

	var b strings.Builder
	b.WriteString("table inet zjpanel {\n")

	writeBanSets(&b)
	writePortSet(&b, "allow_tcp", tcpSpecs)
	writePortSet(&b, "allow_udp", udpSpecs)
	// 端口转发专用放行链：只由面板/Agent 局部刷新，不参与整表重建。
	b.WriteString("\t# 端口转发专用放行链（由 portforward 模块局部刷新）\n")
	b.WriteString("\tchain pf_allow {\n\t}\n\n")

	// ---- INPUT：保护宿主机自身端口与服务 ----
	b.WriteString("\tchain input {\n")
	b.WriteString("\t\ttype filter hook input priority filter; policy drop;\n\n")
	b.WriteString("\t\t# [Layer 1] 本地回环无条件放行\n")
	b.WriteString("\t\tiifname \"lo\" accept\n\n")
	b.WriteString("\t\t# [Layer 2] 动态威胁封禁最优先（WAF 阶梯封禁 / SSH 爆破）\n")
	b.WriteString("\t\tip saddr @ban_v4 drop\n")
	b.WriteString("\t\tip6 saddr @ban_v6 drop\n\n")
	b.WriteString("\t\t# [Layer 2.5] 端口转发监听端口（黑名单之后）\n")
	b.WriteString("\t\tjump pf_allow\n\n")
	b.WriteString("\t\t# [Layer 3] 有状态回包与非法状态\n")
	b.WriteString("\t\tct state established,related accept\n")
	b.WriteString("\t\tct state invalid drop\n\n")
	b.WriteString("\t\t# [Layer 4] 基础 ICMP / PMTUD（防止 HTTPS 大包卡死）\n")
	b.WriteString("\t\tip protocol icmp icmp type { echo-request, destination-unreachable, time-exceeded } accept\n")
	b.WriteString("\t\tip6 nexthdr icmpv6 icmpv6 type { echo-request, destination-unreachable, packet-too-big, time-exceeded, nd-neighbor-solicit, nd-neighbor-advert, nd-router-advert } accept\n")
	b.WriteString("\t\tudp sport 67 udp dport 68 accept\n\n")
	writeAntiSpoof(&b, opt.WanInterface, "\t\t")
	b.WriteString("\t\t# [Layer 6] 天然内网直通（结构性放行，无开关）\n")
	writeInterfaceAccepts(&b, "\t\t", DirectInterfaces)
	writePrivateAccepts(&b, "\t\t")
	writeManagement(&b, opt, settings, false)
	writeRuleCounters(&b, enabled, false)
	b.WriteString("\n\t\t# [Layer 7] 公网白名单端口\n")
	b.WriteString("\t\ttcp dport @allow_tcp accept\n")
	b.WriteString("\t\tudp dport @allow_udp accept\n")
	writeSourceRules(&b, "\t\t", enabled, false)
	b.WriteString("\t}\n\n")

	// ---- FORWARD：前置管控 Docker 映射端口 + 放行容器出网与内部转发 ----
	b.WriteString("\tchain forward {\n")
	b.WriteString("\t\t# priority -5 早于 Docker 默认 filter(0)，实现前置防火墙拦截语义\n")
	b.WriteString("\t\ttype filter hook forward priority -5; policy drop;\n\n")
	b.WriteString("\t\t# [Layer 1] 回环转发（宿主机 127.0.0.1:<port> DNAT 至容器）\n")
	b.WriteString("\t\tiifname \"lo\" accept\n\n")
	b.WriteString("\t\t# [Layer 2] 动态威胁封禁\n")
	b.WriteString("\t\tip saddr @ban_v4 drop\n")
	b.WriteString("\t\tip6 saddr @ban_v6 drop\n\n")
	b.WriteString("\t\t# [Layer 3] 容器主动出网的公网回包（DNS/HTTPS 等）\n")
	b.WriteString("\t\tct state established,related accept\n")
	b.WriteString("\t\tct state invalid drop\n\n")
	writeAntiSpoof(&b, opt.WanInterface, "\t\t")
	b.WriteString("\t\t# [Layer 5] 容器间/容器访问宿主机/组网隧道天然放行\n")
	writeInterfaceAccepts(&b, "\t\t", DirectInterfaces)
	writePrivateAccepts(&b, "\t\t")
	writeManagement(&b, opt, settings, true)
	writeRuleCounters(&b, enabled, true)
	b.WriteString("\n\t\t# [Layer 6] 公网直接访问 Docker 映射端口（按 DNAT 前原始目标端口匹配）\n")
	for _, proto := range []string{ProtoTCP, ProtoUDP} {
		fmt.Fprintf(&b, "\t\t%s accept\n", dnatMatch(proto, "@allow_"+proto))
	}
	writeSourceRules(&b, "\t\t", enabled, true)
	b.WriteString("\t}\n")
	b.WriteString("}\n")

	script := b.String()
	res := Result{
		Script: script, Hash: hashScript(script),
		AllowTCP: tcpPorts, AllowUDP: udpPorts,
		ProtectedTCPPorts: protected,
	}
	return res, nil
}

func disabledScript() string {
	return `table inet zjpanel {
	set ban_v4 {
		type ipv4_addr
		flags interval, timeout
	}

	set ban_v6 {
		type ipv6_addr
		flags interval, timeout
	}

	chain pf_allow {
	}

	chain input {
		type filter hook input priority filter; policy accept;
		iifname "lo" accept
		ip saddr @ban_v4 drop
		ip6 saddr @ban_v6 drop
		jump pf_allow
	}

	chain forward {
		type filter hook forward priority -5; policy accept;
		ip saddr @ban_v4 drop
		ip6 saddr @ban_v6 drop
	}
}
`
}

func writeBanSets(b *strings.Builder) {
	b.WriteString("\t# ------------------------------------------------------------------\n")
	b.WriteString("\t# 集合定义（Sets）：动态封禁带内核级 TTL\n")
	b.WriteString("\t# ------------------------------------------------------------------\n")
	b.WriteString("\tset ban_v4 {\n\t\ttype ipv4_addr\n\t\tflags interval, timeout\n\t}\n\n")
	b.WriteString("\tset ban_v6 {\n\t\ttype ipv6_addr\n\t\tflags interval, timeout\n\t}\n\n")
}

func writePortSet(b *strings.Builder, name string, elems []string) {
	fmt.Fprintf(b, "\tset %s {\n\t\ttype inet_service\n\t\tflags interval\n", name)
	if len(elems) > 0 {
		fmt.Fprintf(b, "\t\telements = { %s }\n", strings.Join(elems, ", "))
	}
	b.WriteString("\t}\n\n")
}

func writeAntiSpoof(b *strings.Builder, iface, indent string) {
	if strings.TrimSpace(iface) == "" {
		b.WriteString(indent + "# 未探测到独占默认路由的公网网卡（VPC 共存），跳过防私网源 IP 欺骗\n")
		return
	}
	fmt.Fprintf(b, "%s# [Layer 5] 纯公网网卡防私网源 IP 欺骗（iifname %q）\n", indent, iface)
	fmt.Fprintf(b, "%siifname %q ip saddr { %s } drop\n\n", indent, iface, strings.Join(PrivateCIDRsV4, ", "))
}

func writeInterfaceAccepts(b *strings.Builder, indent string, names []string) {
	for _, name := range names {
		fmt.Fprintf(b, "%siifname %q accept\n", indent, name)
	}
}

func writePrivateAccepts(b *strings.Builder, indent string) {
	fmt.Fprintf(b, "%sip saddr { %s } accept\n", indent, strings.Join(PrivateCIDRsV4, ", "))
	fmt.Fprintf(b, "%sip6 saddr { %s } accept\n", indent, strings.Join(PrivateCIDRsV6, ", "))
}

// inet_service 只存端口数字，必须单独匹配传输协议。空端口表示限定来源的全部端口。
func dnatMatch(proto, port string) string {
	match := "meta l4proto " + proto + " ct status dnat"
	if port != "" {
		match += " ct original proto-dst " + port
	}
	return match
}

// UpgradeProtocolMatches 仅替换旧生成器的两条完整规则行。快照可能缺少 SSH 端口字段，
// 不能按当前机器环境重新生成，否则会改变已确认的端口、接口或来源。
func UpgradeProtocolMatches(script string) (string, string) {
	for _, proto := range []string{ProtoTCP, ProtoUDP} {
		set := "@allow_" + proto
		old := "\n\t\tct status dnat ct original proto-dst " + set + " accept\n"
		script = strings.ReplaceAll(script, old, "\n\t\t"+dnatMatch(proto, set)+" accept\n")
	}
	return script, hashScript(script)
}

func ProtocolScoped(script string) bool {
	for _, proto := range []string{ProtoTCP, ProtoUDP} {
		if !strings.Contains(script, "\n\t\t"+dnatMatch(proto, "@allow_"+proto)+" accept\n") {
			return false
		}
	}
	return true
}

// writeSourceRules 输出限定来源的白名单规则（INPUT 与 FORWARD 各一套）。
func writeSourceRules(b *strings.Builder, indent string, rules []Rule, forward bool) {
	for _, r := range rules {
		if r.SourceCIDR == "" {
			continue
		}
		for _, line := range sourceRuleLines(r, forward) {
			fmt.Fprintf(b, "%s%s accept%s\n", indent, line, ruleComment(r))
		}
	}
}

// sourceRuleLines 生成限定来源规则的一条或多条 nft 匹配表达式。
// 来源可包含多个 IPv4/IPv6 CIDR：按地址族分别生成 `ip saddr` / `ip6 saddr`，
// 同族多地址合并为 nft 集合 `{ a, b }`。
// FORWARD 链在 DNAT 后端口已变成容器内端口，因此必须用 conntrack
// 原始目标端口匹配，并限定在 DNAT 连接上（不存在降级路径）。
func sourceRuleLines(r Rule, forward bool) []string {
	sources, _ := SplitSources(r.SourceCIDR)
	var v4, v6 []string
	for _, s := range sources {
		if strings.Contains(s, ":") {
			v6 = append(v6, s)
		} else {
			v4 = append(v4, s)
		}
	}
	lo, hi, _ := ParsePortSpec(r.PortSpec)
	port := FormatPortSpec(lo, hi)
	var out []string

	emit := func(family string, addrs []string) {
		if len(addrs) == 0 {
			return
		}
		src := family + " saddr " + sourceExpr(addrs)
		for _, proto := range []string{ProtoTCP, ProtoUDP} {
			if r.Proto != ProtoBoth && r.Proto != proto {
				continue
			}
			match := portMatch(proto, port, forward)
			out = append(out, src+" "+match)
		}
	}
	emit("ip", v4)
	emit("ip6", v6)
	return out
}

func sourceExpr(addrs []string) string {
	if len(addrs) == 1 {
		return addrs[0]
	}
	return "{ " + strings.Join(addrs, ", ") + " }"
}

func ruleComment(r Rule) string {
	if r.Comment == "" {
		return ""
	}
	return fmt.Sprintf(" comment %q", r.Comment)
}

func hashScript(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

func uniqueInts(in []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(in))
	for _, n := range in {
		if n <= 0 || n > 65535 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// publicPorts 只合并不限制来源的同协议端口。nft 的 interval 集合不允许
// 重叠（例如面板 TCP 9000 落在 8900-9100 内）；快照和计数器仍逐规则保留。
func publicPorts(proto string, protected []int, rules []Rule) (singles []int, elements []string) {
	type interval struct{ lo, hi int }
	var spans []interval
	for _, p := range protected {
		spans = append(spans, interval{p, p})
		singles = append(singles, p)
	}
	for _, r := range rules {
		if r.SourceCIDR != "" || (r.Proto != proto && r.Proto != ProtoBoth) {
			continue
		}
		lo, hi, _ := ParsePortSpec(r.PortSpec) // 进入生成器前已校验
		spans = append(spans, interval{lo, hi})
		if lo == hi {
			singles = append(singles, lo)
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].lo < spans[j].lo })
	for len(spans) > 0 {
		merged := spans[0]
		spans = spans[1:]
		for len(spans) > 0 && spans[0].lo <= merged.hi {
			merged.hi = max(merged.hi, spans[0].hi)
			spans = spans[1:]
		}
		elements = append(elements, FormatPortSpec(merged.lo, merged.hi))
	}
	return uniqueInts(singles), elements
}

// ProtectedTCPPorts 合并 SSH 与同机面板端口；显式管理限制由 managementPorts 处理。
func ProtectedTCPPorts(panelPort int, includePanel bool, sshPorts []int) []int {
	out := append([]int(nil), sshPorts...)
	// 22 和探测到的端口使用同一套管理策略，即使未找到 sshd 配置也不能漏掉 22。
	out = append(out, 22)
	if includePanel {
		out = append(out, panelPort)
	}
	return uniqueInts(out)
}
