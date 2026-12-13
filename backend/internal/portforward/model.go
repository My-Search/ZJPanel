// Package portforward 主机端口转发的数据面与模型定义。
//
// 本包同时被面板进程（本机模式）与 zjagent（远程主机模式）复用：
//   - Manager 负责 listener 生命周期、原子 apply、状态持久化；
//   - Model/Validate 负责跨面板与 Agent 的配置契约；
//   - AllowRule 负责把监听端口转换成 nftables pf_allow 规则。
//
// 这里不依赖 panel DB，避免 Agent 二进制引入 GORM。
package portforward

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

type Protocol string

const (
	ProtoTCP  Protocol = "tcp"
	ProtoUDP  Protocol = "udp"
	ProtoBoth Protocol = "both"
)

type ProxyProtocolVersion string

const (
	ProxyProtoNone ProxyProtocolVersion = "none"
	ProxyProtoV1   ProxyProtocolVersion = "v1"
	ProxyProtoV2   ProxyProtocolVersion = "v2"
)

const (
	// MinAgentVersion 端口转发 WS RPC 的最低 Agent 版本；首次随 v1.0.69 发布。
	MinAgentVersion = "1.0.69"

	StatePending   = "pending"
	StateListening = "listening"
	StateFailed    = "failed"
	StateDisabled  = "disabled"

	StatusActive       = "active"
	StatusPartial      = "partial"
	StatusFailed       = "failed"
	StatusDisabled     = "disabled"
	StatusAgentOffline = "agent_offline"
	StatusAgentTooOld  = "agent_too_old"
	StatusSyncRequired = "sync_required"
)

var (
	ErrAgentOffline = errors.New("Agent 离线")
	ErrAgentTooOld  = errors.New("Agent 版本过低，不支持端口转发")
)

// RelayTarget 描述一条跨主机转发的中继目标（虚拟组网）。
//
// 入口主机的 worker 不在本地拨号，而是经面板中继连到 HostID 对应主机的 Agent，
// 由该 Agent 拨 DstAddr:DstPort。DstAddr 默认 127.0.0.1（目标主机本地服务）。
// 字段带 omitempty：老版本 Agent 反序列化时直接忽略，行为退化为普通本机转发。
type RelayTarget struct {
	HostID  uint   `json:"hostId"`
	DstAddr string `json:"dstAddr"`
	DstPort int    `json:"dstPort"`
}

// Spec 描述单条端口转发的期望配置。JSON 字段与 Agent RPC / REST 请求保持一致。
type Spec struct {
	ID                         uint                 `json:"id"`
	Name                       string               `json:"name"`
	Enabled                    bool                 `json:"enabled"`
	ListenAddr                 string               `json:"listenAddr"`
	ListenPort                 int                  `json:"listenPort"`
	Protocol                   Protocol             `json:"protocol"`
	TargetAddr                 string               `json:"targetAddr"`
	TargetPort                 int                  `json:"targetPort"`
	SourceCIDRs                []string             `json:"sourceCidrs"`
	MaxConns                   int                  `json:"maxConns"`
	ProxyProtocol              ProxyProtocolVersion `json:"proxyProtocol"`
	DropExistingOnTargetChange bool                 `json:"dropExistingOnTargetChange"`
	Relay                      *RelayTarget         `json:"relay,omitempty"`
}

// ListenerStatus 描述单个底层 Socket 监听器（TCP/UDP 各一个）的实时运行状态。
type ListenerStatus struct {
	Key         string `json:"key"`
	MappingID   uint   `json:"mappingId"`
	State       string `json:"state"`
	Error       string `json:"error"`
	ProcessName string `json:"processName,omitempty"`
	PID         int    `json:"pid,omitempty"`
	Conflict    bool   `json:"conflict,omitempty"` // bind 失败是否因端口被占用（与平台/语言无关）
	ActiveConns int    `json:"activeConns"`
	BytesIn     uint64 `json:"bytesIn"`
	BytesOut    uint64 `json:"bytesOut"`
}

// Status 描述整台主机的端口转发汇总状态。
type Status struct {
	Revision        int64            `json:"revision"`
	AppliedRevision int64            `json:"appliedRevision"`
	Status          string           `json:"status"`
	LastError       string           `json:"lastError,omitempty"`
	Listeners       []ListenerStatus `json:"listeners"`
}

// Event 端口转发运行期事件，供面板事件总线与主机事件流消费。
type Event struct {
	Kind      string `json:"kind"`
	MappingID uint   `json:"mappingId"`
	Detail    string `json:"detail"`
}

// Backend 统一抽象本机进程直调（LocalBackend）与远程 Agent RPC（AgentBackend）。
type Backend interface {
	Apply(ctx context.Context, revision int64, specs []Spec, force bool) (Status, error)
	Status(ctx context.Context) (Status, error)
}

// AllowRule 描述一条需下沉至 nftables pf_allow 子链的内核放行规则。
type AllowRule struct {
	NfProto    string   // ipv4 | ipv6
	Proto      string   // tcp | udp
	ListenAddr string   // 空/通配符表示不限目标 IP；具体地址时生成 daddr 匹配
	Port       int      // 监听端口
	Sources    []string // 对应地址族的合法 CIDR；空表示不限来源
}

// AllowSyncer 由 firewall 模块实现，负责原子刷新 inet zjpanel 的 pf_allow 子链。
type AllowSyncer interface {
	SyncPortForwardAllows(ctx context.Context, rules []AllowRule) error
}

// NormalizeSpec 补齐默认值、去空白，但不做地址合法性判断（交给 ValidateSpec）。
func NormalizeSpec(s Spec) Spec {
	s.Name = strings.TrimSpace(s.Name)
	s.ListenAddr = strings.TrimSpace(s.ListenAddr)
	if s.ListenAddr == "" {
		s.ListenAddr = "0.0.0.0"
	}
	s.Protocol = Protocol(strings.ToLower(strings.TrimSpace(string(s.Protocol))))
	switch s.Protocol {
	case ProtoTCP, ProtoUDP, ProtoBoth:
	case "":
		s.Protocol = ProtoTCP
	}
	s.TargetAddr = strings.TrimSpace(s.TargetAddr)
	s.ProxyProtocol = ProxyProtocolVersion(strings.ToLower(strings.TrimSpace(string(s.ProxyProtocol))))
	switch s.ProxyProtocol {
	case ProxyProtoNone, ProxyProtoV1, ProxyProtoV2:
	case "":
		s.ProxyProtocol = ProxyProtoNone
	}
	if s.MaxConns < 0 {
		s.MaxConns = 0
	}
	s.SourceCIDRs = normalizeSourceStrings(s.SourceCIDRs)
	if s.Relay != nil {
		s.Relay.DstAddr = strings.TrimSpace(s.Relay.DstAddr)
		if s.Relay.DstAddr == "" {
			s.Relay.DstAddr = "127.0.0.1"
		}
	}
	return s
}

// ValidateSpec 校验归一化后的配置。
func ValidateSpec(s Spec) error {
	s = NormalizeSpec(s)
	if s.ListenPort < 1 || s.ListenPort > 65535 {
		return fmt.Errorf("监听端口必须在 1~65535 之间")
	}
	if s.TargetPort < 1 || s.TargetPort > 65535 {
		return fmt.Errorf("目标端口必须在 1~65535 之间")
	}
	switch s.Protocol {
	case ProtoTCP, ProtoUDP, ProtoBoth:
	default:
		return fmt.Errorf("未知协议: %s", s.Protocol)
	}
	if _, _, err := parseListenAddr(s.ListenAddr); err != nil {
		return err
	}
	target, err := parseTargetAddr(s.TargetAddr)
	if err != nil {
		return err
	}
	if target.IsUnspecified() {
		return fmt.Errorf("目标地址不能是 0.0.0.0 或 ::")
	}
	if target.IsMulticast() || target.IsLinkLocalUnicast() || target.IsLinkLocalMulticast() {
		return fmt.Errorf("目标地址不能是组播/链路本地/云元数据地址")
	}
	if (s.Protocol == ProtoUDP || s.Protocol == ProtoBoth) && s.ProxyProtocol != ProxyProtoNone {
		return fmt.Errorf("UDP（含 TCP+UDP）不支持 PROXY protocol")
	}
	if s.MaxConns > 65535 {
		return fmt.Errorf("最大连接数不能超过 65535")
	}
	if _, err := parsedSources(s.SourceCIDRs); err != nil {
		return err
	}
	if err := validateSourceFamily(s.ListenAddr, s.SourceCIDRs); err != nil {
		return err
	}
	if s.Relay != nil {
		if s.Relay.HostID == 0 {
			return fmt.Errorf("跨主机转发缺少目标主机")
		}
		dst, err := parseTargetAddr(s.Relay.DstAddr)
		if err != nil {
			return fmt.Errorf("中继目标地址不合法: %s", s.Relay.DstAddr)
		}
		if dst.IsUnspecified() || dst.IsMulticast() || dst.IsLinkLocalUnicast() || dst.IsLinkLocalMulticast() {
			return fmt.Errorf("中继目标地址不能是通配/组播/链路本地地址")
		}
		if s.Relay.DstPort < 1 || s.Relay.DstPort > 65535 {
			return fmt.Errorf("中继目标端口必须在 1~65535 之间")
		}
	}
	return nil
}

// RelayDstAddr 返回中继目标地址（未配置时回落 127.0.0.1），用于落库展示。
func (s Spec) RelayDstAddr() string {
	if s.Relay == nil {
		return ""
	}
	if strings.TrimSpace(s.Relay.DstAddr) == "" {
		return "127.0.0.1"
	}
	return s.Relay.DstAddr
}

// ListenerKeys 返回协议展开后的监听键（both 展开为 tcp + udp）。
func (s Spec) ListenerKeys() []string {
	if !s.Enabled {
		return nil
	}
	protocols := []Protocol{ProtoTCP}
	switch s.Protocol {
	case ProtoTCP:
	case ProtoUDP:
		protocols = []Protocol{ProtoUDP}
	case ProtoBoth:
		protocols = []Protocol{ProtoTCP, ProtoUDP}
	}
	out := make([]string, 0, len(protocols))
	for _, p := range protocols {
		out = append(out, listenerKey(p, s.ListenAddr, s.ListenPort))
	}
	return out
}

func listenerKey(proto Protocol, addr string, port int) string {
	return fmt.Sprintf("%s/%s:%d", proto, addr, port)
}

// ValidateConflict 检查候选规则与同主机已有规则的监听冲突。
// 处理通配地址包含关系：:: 与任何地址冲突；0.0.0.0 与任意 IPv4 冲突；
// 具体 IP 仅同值冲突。协议按 tcp/udp 展开后求交集。
func ValidateConflict(existing []Spec, candidate Spec) error {
	candidate = NormalizeSpec(candidate)
	for _, old := range existing {
		if old.ID != 0 && candidate.ID != 0 && old.ID == candidate.ID {
			continue
		}
		old = NormalizeSpec(old)
		if old.ListenPort != candidate.ListenPort {
			continue
		}
		if !protocolsIntersect(old.Protocol, candidate.Protocol) {
			continue
		}
		if listenAddrConflict(old.ListenAddr, candidate.ListenAddr) {
			return fmt.Errorf("监听端口冲突：%s:%d 已被「%s」占用", candidate.ListenAddr, candidate.ListenPort, old.Name)
		}
	}
	return nil
}

func protocolsIntersect(a, b Protocol) bool {
	as := protocolSet(a)
	bs := protocolSet(b)
	for k := range as {
		if bs[k] {
			return true
		}
	}
	return false
}

func protocolSet(p Protocol) map[Protocol]bool {
	switch p {
	case ProtoBoth:
		return map[Protocol]bool{ProtoTCP: true, ProtoUDP: true}
	case ProtoUDP:
		return map[Protocol]bool{ProtoUDP: true}
	default:
		return map[Protocol]bool{ProtoTCP: true}
	}
}

func listenAddrConflict(a, b string) bool {
	na, va, errA := parseListenAddr(a)
	nb, vb, errB := parseListenAddr(b)
	if errA != nil || errB != nil {
		return a == b
	}
	// :: 双栈会同时占用 IPv4/IPv6，和任何监听地址都冲突。
	if isWildcardV6(a) || isWildcardV6(b) {
		return true
	}
	if isWildcardV4(a) || isWildcardV4(b) {
		// 0.0.0.0 占用所有 IPv4；与具体 IPv6 可共存。
		if isWildcardV4(a) && isWildcardV4(b) {
			return true
		}
		if isWildcardV4(a) {
			return vb == 4
		}
		return va == 4
	}
	if va != vb {
		return false
	}
	return na == nb
}

func isWildcardV4(addr string) bool { return strings.TrimSpace(addr) == "0.0.0.0" }
func isWildcardV6(addr string) bool { return strings.TrimSpace(addr) == "::" }

// ListenAddrWildcard 返回监听地址是否通配所有网卡；空值等价于 0.0.0.0
// （NormalizeSpec 会把空值补成 0.0.0.0，旧行可能仍是空字符串）。
func ListenAddrWildcard(addr string) bool {
	a := strings.TrimSpace(addr)
	return a == "" || a == "0.0.0.0" || a == "::"
}

// ListenAddrWildcard 返回是否监听所有地址（0.0.0.0 或 ::）。
func (s Spec) ListenAddrWildcard() bool {
	return ListenAddrWildcard(s.ListenAddr)
}

// AllowsAnySource 判断来源列表是否等价于「所有来源」：空列表，或只包含
// 0.0.0.0/0、::/0。显式写全零网段与留空完全等价，不能当成限制。
func AllowsAnySource(sources []string) bool {
	if len(sources) == 0 {
		return true
	}
	for _, raw := range sources {
		s := strings.TrimSpace(raw)
		if s != "0.0.0.0/0" && s != "::/0" {
			return false
		}
	}
	return true
}

// parseListenAddr 返回 listen 地址的标准化字符串与地址族（4/6）。
func parseListenAddr(addr string) (string, int, error) {
	addr = strings.TrimSpace(addr)
	if addr == "0.0.0.0" {
		return addr, 4, nil
	}
	if addr == "::" {
		return addr, 6, nil
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return "", 0, fmt.Errorf("监听地址不合法: %s", addr)
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String(), 4, nil
	}
	return a.String(), 6, nil
}

func parseTargetAddr(addr string) (netip.Addr, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(addr))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("目标地址必须是 IP 字面量: %s", addr)
	}
	return a.Unmap(), nil
}

func normalizeSourceStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == ' ' || r == '\t'
		}) {
			part = strings.TrimSpace(part)
			if part == "" || strings.EqualFold(part, "allow") || strings.EqualFold(part, "deny") {
				continue
			}
			norm, err := normalizeOneSource(part)
			if err != nil {
				norm = part
			}
			if !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		}
	}
	sort.Strings(out)
	return out
}

// parsedSources 解析来源列表，返回地址族与规范化字符串。
func parsedSources(in []string) ([]sourceEntry, error) {
	out := make([]sourceEntry, 0, len(in))
	for _, raw := range in {
		norm, err := normalizeOneSource(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("来源地址不合法: %s", raw)
		}
		p, err := netip.ParsePrefix(normalizePrefix(norm))
		if err != nil {
			return nil, fmt.Errorf("来源地址不合法: %s", raw)
		}
		out = append(out, sourceEntry{Text: norm, Prefix: p.Masked(), Family: familyOf(p.Addr())})
	}
	return out, nil
}

type sourceEntry struct {
	Text   string
	Prefix netip.Prefix
	Family int
}

func normalizeOneSource(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("空地址")
	}
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			return "", err
		}
		return p.Masked().String(), nil
	}
	a, err := netip.ParseAddr(raw)
	if err != nil {
		return "", err
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String(), nil
	}
	return a.String(), nil
}

func familyOf(a netip.Addr) int {
	if a.Unmap().Is4() {
		return 4
	}
	return 6
}

func validateSourceFamily(listenAddr string, sources []string) error {
	_, family, err := parseListenAddr(listenAddr)
	if err != nil {
		return err
	}
	if family == 4 {
		for _, s := range sources {
			p, err := netip.ParsePrefix(normalizePrefix(s))
			if err != nil {
				return fmt.Errorf("来源地址不合法: %s", s)
			}
			if familyOf(p.Addr()) != 4 {
				return fmt.Errorf("IPv4 监听地址不能配置 IPv6 来源: %s", s)
			}
		}
		return nil
	}
	if isWildcardV6(listenAddr) {
		// :: 双栈允许混合来源；后续按地址族拆分。
		return nil
	}
	for _, s := range sources {
		p, err := netip.ParsePrefix(normalizePrefix(s))
		if err != nil {
			return fmt.Errorf("来源地址不合法: %s", s)
		}
		if familyOf(p.Addr()) != 6 {
			return fmt.Errorf("IPv6 监听地址不能配置 IPv4 来源: %s", s)
		}
	}
	return nil
}

func normalizePrefix(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		return s
	}
	if a, err := netip.ParseAddr(s); err == nil {
		if a.Unmap().Is4() {
			return a.Unmap().String() + "/32"
		}
		return a.String() + "/128"
	}
	return s
}

// SourceMatches 判断客户端地址是否在来源列表中（空列表表示不限制）。
func SourceMatches(sources []string, addr netip.Addr) bool {
	if len(sources) == 0 {
		return true
	}
	addr = addr.Unmap()
	for _, raw := range sources {
		p, err := netip.ParsePrefix(normalizePrefix(raw))
		if err != nil {
			continue
		}
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// AddrFromNetAddr 把 net.Addr 转为 netip.Addr，兼容 IPv4-mapped IPv6。
func AddrFromNetAddr(a interface{ String() string }) (netip.Addr, bool) {
	host := a.String()
	if i := strings.LastIndex(host, ":"); i >= 0 {
		// net.TCPAddr.String() 可能是 [::1]:1234 或 1.2.3.4:1234
		if j := strings.LastIndex(host, "]"); j >= 0 {
			host = strings.Trim(host[1:j], "[]")
		} else {
			host = host[:i]
		}
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}
