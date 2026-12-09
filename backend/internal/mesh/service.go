// Package mesh 主机虚拟组网的控制面。
//
// 组网有两层含义，分别由两个数据面承载：
//   - 跨主机端口转发：两端 Agent 出站连面板，字节流经 relay 包透传（不需要 TUN）；
//   - 三层隧道：开启 TunnelEnabled 的主机由 Agent 建 TUN 网卡并注入 10.10.0.0/24
//     路由，IP 包经 meshtun 包在面板转发。开启后宿主机可直接 ping 通组网地址。
//
// 本包只负责控制面：虚拟 IP 分配、隧道开关与准入、组网概览聚合、端口转发规则的中继准入。
package mesh

import (
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
	"zjpanel/backend/internal/relay"
)

// CIDR 组网逻辑网段。.1 保留给面板自身，主机从 .2 起分配。
const CIDR = "10.10.0.0/24"

const (
	panelMeshIP = "10.10.0.1"
	firstHost   = 2
	lastHost    = 254
)

// ErrHostOffline 目标主机离线或缺少中继能力；HTTP 层用 errors.Is 判断状态码，
// 避免依赖错误文案里的中文子串。
var ErrHostOffline = portforwardpanel.ErrTargetAgentOffline

// AgentExec 面板向 Agent 下发指令的能力（由 agent.Service 实现）。
type AgentExec interface {
	Exec(hostID uint, kind string, params map[string]any, timeout time.Duration) (relay.ExecResult, error)
	Online(hostID uint) bool
	// RTT 主机 ↔ 面板控制面往返时间（微秒）；0 表示未测量/已过期。
	RTT(hostID uint) int64
}

// Service 组网控制面。
type Service struct {
	db    *gorm.DB
	exec  AgentExec
	relay *relay.Service
	pf    *portforwardpanel.Service
	tun   TunnelRouter

	mu sync.Mutex // 串行化虚拟 IP 分配，保证唯一

	// idxMu 保护 ipIndex：组网地址 → 主机 ID 的内存索引。
	// 隧道数据面按包速转发，若每个包都查一次库，SQLite 会被打成瓶颈
	// （ping 1000 pps 就是 1000 次 SELECT/s）。因此这里维护一份只读索引，
	// 由 mesh_ip / tunnel_enabled 的写路径失效后按需重建。
	idxMu   sync.RWMutex
	ipIndex map[netip.Addr]uint // nil 表示待重建
}

// TunnelRouter 隧道数据面的面板侧能力（由 meshtun.Service 实现）。
// 用接口而不是具体类型，避免 mesh 与 meshtun 互相依赖（meshtun 反向调用本包做准入）。
type TunnelRouter interface {
	// Online 该主机当前是否有活跃隧道。
	Online(hostID uint) bool
	// StatsFor 单台主机的隧道收发统计。
	StatsFor(hostID uint) (rx, tx, drops uint64, up bool, ok bool)
	// CloseHost 主动关闭该主机的隧道连接（关闭期望状态/删除/换绑时用）。
	CloseHost(hostID uint)
}

func New(db *gorm.DB, exec AgentExec) *Service {
	return &Service{db: db, exec: exec}
}

// SetPortForward 注入端口转发控制面（规则 CRUD 与运行态都复用它的实现）。
func (s *Service) SetPortForward(pf *portforwardpanel.Service) { s.pf = pf }

// SetRelay 注入中继服务（中继服务又反向引用本服务做准入查询，故分两步装配）。
func (s *Service) SetRelay(r *relay.Service) { s.relay = r }

// Relay 返回中继服务。
func (s *Service) Relay() *relay.Service { return s.relay }

// SetTunnelRouter 注入隧道数据面（用于概览里展示隧道状态与流量）。
func (s *Service) SetTunnelRouter(t TunnelRouter) { s.tun = t }

// ==================== 虚拟 IP 分配 ====================

// EnsureMeshIP 确保主机有虚拟 IP：已有则直接返回，否则从 .2 起找第一个空闲地址。
// 在 Agent 首次 hello 与面板启动时调用。
func (s *Service) EnsureMeshIP(hostID uint) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var h model.SshHost
	if err := s.db.Select("id", "mesh_ip", "local").First(&h, hostID).Error; err != nil {
		return "", fmt.Errorf("主机不存在")
	}
	if h.Local {
		return "", fmt.Errorf("内置本机不参与虚拟组网")
	}
	if h.MeshIP != "" {
		return h.MeshIP, nil
	}

	var used []string
	if err := s.db.Model(&model.SshHost{}).Where("mesh_ip <> ''").Pluck("mesh_ip", &used).Error; err != nil {
		return "", err
	}
	ip, ok := nextFreeIP(used)
	if !ok {
		return "", fmt.Errorf("组网地址池已耗尽（%s）", CIDR)
	}
	if err := s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("mesh_ip", ip).Error; err != nil {
		return "", err
	}
	s.ResetIndex()
	return ip, nil
}

// nextFreeIP 从 used 之外挑第一个可用地址（.1 保留，.2~.254）。
func nextFreeIP(used []string) (string, bool) {
	taken := make(map[string]bool, len(used))
	for _, u := range used {
		taken[strings.TrimSpace(u)] = true
	}
	for i := firstHost; i <= lastHost; i++ {
		ip := fmt.Sprintf("10.10.0.%d", i)
		if !taken[ip] {
			return ip, true
		}
	}
	return "", false
}

// EnsureAllMeshIPs 启动时为存量主机补齐虚拟 IP。
//
// 内置「本机」不参与隧道，不占组网地址；历史版本可能给它分配过，这里一并清掉，
// 地址池才能全部留给真正参与组网的主机。
func (s *Service) EnsureAllMeshIPs() {
	_ = s.db.Model(&model.SshHost{}).
		Where("local = ? AND mesh_ip <> ''", true).Update("mesh_ip", "").Error
	var hosts []model.SshHost
	if err := s.db.Select("id", "mesh_ip").
		Where("mesh_ip = '' AND local = ?", false).Find(&hosts).Error; err != nil {
		return
	}
	for _, h := range hosts {
		if _, err := s.EnsureMeshIP(h.ID); err != nil {
			slog.Warn("分配组网虚拟 IP 失败", "host", h.ID, "err", err)
		}
	}
}

// ReleaseMeshIP 删除主机时清空地址，供后续复用。
func (s *Service) ReleaseMeshIP(hostID uint) {
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("mesh_ip", "").Error
}

// ==================== 中继准入（relay.SpecLookup） ====================

// AuthorizeEntry 校验入口主机上的规则确实是跨主机规则，且目标主机有虚拟 IP。
// 返回目标侧真实拨号参数（DstAddr/DstPort 来自规则，不信任 Agent 上报）。
func (s *Service) AuthorizeEntry(hostID, specID uint) (relay.RelaySpec, error) {
	var rule model.PortForward
	if err := s.db.First(&rule, "id = ? AND host_id = ?", specID, hostID).Error; err != nil {
		return relay.RelaySpec{}, fmt.Errorf("规则不存在或不属于该主机")
	}
	if !rule.Enabled {
		return relay.RelaySpec{}, fmt.Errorf("规则已停用")
	}
	if !rule.Relay || rule.DstHostID == 0 {
		return relay.RelaySpec{}, fmt.Errorf("该规则不是跨主机规则")
	}
	var dst model.SshHost
	if err := s.db.Select("id", "mesh_ip", "local").First(&dst, rule.DstHostID).Error; err != nil {
		return relay.RelaySpec{}, fmt.Errorf("目标主机不存在")
	}
	addr := strings.TrimSpace(rule.DstAddr)
	if addr == "" {
		addr = "127.0.0.1"
	}
	proto := "tcp"
	if strings.EqualFold(rule.Protocol, "udp") {
		proto = "udp"
	}
	return relay.RelaySpec{
		DstHostID: rule.DstHostID,
		DstAddr:   addr,
		DstPort:   rule.TargetPort,
		Proto:     proto,
		// 目标是内置「本机」时没有 Agent 连接可回连，由面板进程直接拨号。
		Local: dst.Local,
	}, nil
}

// ==================== 隧道准入与开关 ====================

// AuthorizeTunnel 隧道数据面的准入：主机必须存在、已开启隧道、有组网地址、
// 且 Agent 在线并具备 tunnel 能力。
//
// 与 AuthorizeEntry 的区别：那个按「规则」准入（需要 specID），隧道连接没有规则，
// 只按主机准入，因此单独一个方法。
func (s *Service) AuthorizeTunnel(hostID uint) (netip.Addr, error) {
	var h model.SshHost
	if err := s.db.Select("id", "local", "mesh_ip", "tunnel_enabled", "agent_caps", "agent_status").
		First(&h, hostID).Error; err != nil {
		return netip.Addr{}, fmt.Errorf("主机不存在")
	}
	if h.Local {
		return netip.Addr{}, fmt.Errorf("内置本机不参与隧道")
	}
	if !h.TunnelEnabled {
		return netip.Addr{}, fmt.Errorf("该主机未启用隧道")
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(h.MeshIP))
	if err != nil || !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("该主机没有可用的组网地址")
	}
	if !hasCap(h.AgentCaps, "tunnel") {
		return netip.Addr{}, fmt.Errorf("Agent 缺少 tunnel 能力，请升级 Agent")
	}
	return addr, nil
}

// ResolveMeshIP 按组网地址反查主机 ID（隧道转发时查路由表用）。
// 返回 0 表示该地址不属于任何主机。
//
// 走内存索引而不是直接查库：这是每个转发包都要走的热路径。
func (s *Service) ResolveMeshIP(addr netip.Addr) uint {
	if !addr.Is4() {
		return 0
	}
	return s.meshIndex()[addr]
}

// ResetIndex 让地址索引失效，下次转发时按库重建。
// mesh_ip / tunnel_enabled 变更、备份恢复后都要调用。
func (s *Service) ResetIndex() {
	s.idxMu.Lock()
	s.ipIndex = nil
	s.idxMu.Unlock()
}

// meshIndex 取（必要时重建）组网地址索引。
//
// 只收「已开启隧道」的主机：未开隧道的主机收不到包，查出来也没意义。
func (s *Service) meshIndex() map[netip.Addr]uint {
	s.idxMu.RLock()
	idx := s.ipIndex
	s.idxMu.RUnlock()
	if idx != nil {
		return idx
	}

	s.idxMu.Lock()
	defer s.idxMu.Unlock()
	if s.ipIndex != nil { // 期间别的 goroutine 已重建
		return s.ipIndex
	}
	idx = map[netip.Addr]uint{}
	var hosts []model.SshHost
	err := s.db.Select("id", "mesh_ip").
		Where("tunnel_enabled = ? AND mesh_ip <> ''", true).Find(&hosts).Error
	if err != nil {
		// 重建失败不缓存空表，否则一次瞬时错误会让路由永久失效。
		slog.Warn("组网地址索引重建失败", "err", err)
		return idx
	}
	for _, h := range hosts {
		if a, err := netip.ParseAddr(h.MeshIP); err == nil {
			idx[a] = h.ID
		}
	}
	s.ipIndex = idx
	return idx
}

// SetTunnelEnabled 开启/关闭某台主机的隧道，并把期望状态下发给 Agent。
//
// 返回后 DB 里的 TunnelEnabled 已更新；实际建链由 Agent 收到指令后完成，
// 状态经 tunnel_status 回报写入 TunnelStatus。
func (s *Service) SetTunnelEnabled(hostID uint, enabled bool) error {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return fmt.Errorf("主机不存在")
	}
	if h.Local {
		return fmt.Errorf("内置本机不参与隧道（面板容器内不建 TUN）")
	}
	if enabled {
		if !s.exec.Online(hostID) {
			return fmt.Errorf("Agent 不在线，无法开启隧道")
		}
		if !hasCap(h.AgentCaps, "tunnel") {
			return fmt.Errorf("Agent 缺少 tunnel 能力，请先升级 Agent")
		}
		// 开启隧道要求有组网地址；没有就现分配一个。
		ip, err := s.EnsureMeshIP(hostID)
		if err != nil {
			return err
		}
		h.MeshIP = ip
	}

	status := "disabled"
	if enabled {
		status = "pending"
	}
	if err := s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Updates(map[string]any{
			"tunnel_enabled": enabled,
			"tunnel_status":  status,
			"tunnel_error":   "",
		}).Error; err != nil {
		return err
	}
	// 索引只收已开启隧道的主机，开关一变就要重建。
	s.ResetIndex()

	// 下发到 Agent。失败只回滚期望状态，不让 DB 与 Agent 长期不一致。
	params := map[string]any{
		"enabled": enabled,
		"meshIp":  h.MeshIP,
		"mtu":     tunnelMTU,
	}
	if _, err := s.exec.Exec(hostID, "tunnel_apply", params, 20*time.Second); err != nil {
		_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
			Updates(map[string]any{"tunnel_enabled": !enabled, "tunnel_status": "error", "tunnel_error": err.Error()})
		s.ResetIndex()
		return fmt.Errorf("下发隧道配置失败: %w", err)
	}
	// Agent 答应关闭不等于数据面真的断了：不配合的 Agent 可以继续用已建立的
	// 隧道 WS 发包。期望状态生效后由面板主动收掉连接，以面板状态为准。
	if !enabled && s.tun != nil {
		s.tun.CloseHost(hostID)
	}
	return nil
}

// tunnelMTU 隧道 MTU。1420 给 TCP over TLS 留足头部空间，避免底层分片。
const tunnelMTU = 1420

// OnTunnelStatus Agent 上报隧道状态时落库。
//
// 纯流量帧不带 status（只更新字节数），所以 status 为空时不能整体跳过，
// 否则 Agent 断开后 UI 上就再也看不到断线前的用量。
func (s *Service) OnTunnelStatus(hostID uint, status, name, errMsg string, rx, tx uint64) {
	updates := map[string]any{"tunnel_rx_bytes": rx, "tunnel_tx_bytes": tx}
	if status != "" {
		updates["tunnel_status"] = status
		updates["tunnel_name"] = name
		updates["tunnel_error"] = truncate(errMsg, 500)
	}
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Updates(updates)
}

// TunnelEnabled 主机是否开启了隧道（供 HTTP 层做前置校验）。
func (s *Service) TunnelEnabled(hostID uint) bool {
	var h model.SshHost
	if err := s.db.Select("tunnel_enabled").First(&h, hostID).Error; err != nil {
		return false
	}
	return h.TunnelEnabled
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ==================== 概览聚合 ====================

// Node 组网中的一个节点（主机）。
type Node struct {
	ID        uint   `json:"id"`
	Name      string `json:"name"`
	MeshIP    string `json:"meshIp"`
	PublicIP  string `json:"publicIp"`
	OS        string `json:"os"`
	OSName    string `json:"osName"`
	Online    bool   `json:"online"`
	Local     bool   `json:"local"`
	AgentCaps string `json:"agentCaps"`
	RelayCap  bool   `json:"relayCap"`
	AgentVer  string `json:"agentVersion"`
	// RttUs 该主机 ↔ 面板控制面往返时间（微秒）；0 表示未测量。
	RttUs int64 `json:"rttUs"`

	// ---- 三层隧道 ----
	TunnelEnabled bool   `json:"tunnelEnabled"` // 用户期望状态
	TunnelCap     bool   `json:"tunnelCap"`     // Agent 是否具备 tunnel 能力
	TunnelStatus  string `json:"tunnelStatus"`  // disabled|pending|up|down|error
	TunnelName    string `json:"tunnelName"`    // 网卡名（zj0 / ZJPanel / utunN）
	TunnelError   string `json:"tunnelError"`
	TunnelRx      uint64 `json:"tunnelRx"` // 主机 → 面板
	TunnelTx      uint64 `json:"tunnelTx"` // 面板 → 主机
	TunnelDrops   uint64 `json:"tunnelDrops"`
}

// Rule 跨主机转发规则（含运行态）。
type Rule struct {
	ID          uint   `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	SrcHostID   uint   `json:"srcHostId"`
	SrcHostName string `json:"srcHostName"`
	SrcMeshIP   string `json:"srcMeshIp"`
	ListenAddr  string `json:"listenAddr"`
	ListenPort  int    `json:"listenPort"`
	DstHostID   uint   `json:"dstHostId"`
	DstHostName string `json:"dstHostName"`
	DstMeshIP   string `json:"dstMeshIp"`
	DstAddr     string `json:"dstAddr"`
	DstPort     int    `json:"dstPort"`
	Protocol    string `json:"protocol"`
	SourceCIDRs string `json:"sourceCidrs"`
	Status      string `json:"status"`
	ActiveConns int64  `json:"activeConns"`
	BytesIn     uint64 `json:"bytesIn"`
	BytesOut    uint64 `json:"bytesOut"`
	// LatencyUs 跨主机转发的估算中继 RTT（微秒）= 入口 RTT + 目标 RTT。
	// 两端任一没有有效测量时为 0；本机端按 0ms 参与计算。
	LatencyUs int64                        `json:"latencyUs"`
	Listeners []portforward.ListenerStatus `json:"listeners,omitempty"`
}

// Stats 组网汇总。
type Stats struct {
	TotalNodes  int    `json:"totalNodes"`
	OnlineNodes int    `json:"onlineNodes"`
	TotalRules  int    `json:"totalRules"`
	ActiveRules int    `json:"activeRules"`
	ActiveConns int64  `json:"activeConns"`
	BytesIn     uint64 `json:"bytesIn"`
	BytesOut    uint64 `json:"bytesOut"`

	// ---- 三层隧道 ----
	TunnelEnabled int    `json:"tunnelEnabled"` // 开启隧道的主机数
	TunnelUp      int    `json:"tunnelUp"`      // 隧道真正连上的主机数
	TunnelRx      uint64 `json:"tunnelRx"`
	TunnelTx      uint64 `json:"tunnelTx"`
}

// OverviewRaw 组网总览：节点 + 跨主机规则 + 统计。
// listeners 由调用方按主机查端口转发运行态后传入。
func (s *Service) OverviewRaw(listeners map[uint][]portforward.ListenerStatus) (nodes []Node, rules []Rule, stats Stats) {
	var hosts []model.SshHost
	_ = s.db.Where("local = ? OR local IS NULL", true).Or("agent_status IN ?", []string{"online", "offline"}).Find(&hosts).Error

	byID := make(map[uint]model.SshHost, len(hosts))
	for _, h := range hosts {
		byID[h.ID] = h
	}
	// 控制面 RTT 快照：节点卡片显示自身到面板的 RTT，规则再用两端之和估算中继 RTT。
	rttByHost := make(map[uint]int64, len(hosts))
	rttKnown := make(map[uint]bool, len(hosts))
	for _, h := range hosts {
		n := Node{
			ID: h.ID, Name: h.Name, MeshIP: h.MeshIP, PublicIP: firstNonEmpty(h.Host, h.RemoteIP),
			OS: h.OS, OSName: h.OSName, Local: h.Local, AgentCaps: h.AgentCaps,
			RelayCap: hasCap(h.AgentCaps, "relay"), AgentVer: h.AgentVersion,
			TunnelEnabled: h.TunnelEnabled, TunnelCap: hasCap(h.AgentCaps, "tunnel"),
			TunnelStatus: h.TunnelStatus, TunnelName: h.TunnelName, TunnelError: h.TunnelError,
			TunnelRx: h.TunnelRxBytes, TunnelTx: h.TunnelTxBytes,
		}
		n.Online = h.Local || (h.AgentStatus == "online" && s.exec != nil && s.exec.Online(h.ID))
		if h.Local {
			// 本机到面板就是同进程，视为 0ms 已知。
			rttKnown[h.ID] = true
		} else if n.Online && s.exec != nil {
			if us := s.exec.RTT(h.ID); us > 0 {
				n.RttUs = us
				rttByHost[h.ID] = us
				rttKnown[h.ID] = true
			}
		}
		// 面板侧隧道的实时收发/丢包优先于 Agent 上次上报的累计值：
		// 隧道断开时 Agent 报不上来，但面板知道自己这条连接断了。
		if s.tun != nil {
			if rx, tx, drops, up, ok := s.tun.StatsFor(h.ID); ok {
				n.TunnelRx, n.TunnelTx, n.TunnelDrops = rx, tx, drops
				if up {
					n.TunnelStatus = "up"
				} else if n.TunnelStatus == "up" {
					n.TunnelStatus = "down"
				}
			} else if n.TunnelEnabled && n.TunnelStatus == "up" {
				// 期望开启但面板侧没有连接：已经掉线。
				n.TunnelStatus = "down"
			}
		}
		nodes = append(nodes, n)
		stats.TotalNodes++
		if n.Online {
			stats.OnlineNodes++
		}
		if n.TunnelEnabled {
			stats.TunnelEnabled++
		}
		if n.TunnelStatus == "up" {
			stats.TunnelUp++
		}
		stats.TunnelRx += n.TunnelRx
		stats.TunnelTx += n.TunnelTx
	}

	var rows []model.PortForward
	_ = s.db.Where("relay = ? AND dst_host_id > 0", true).Order("id").Find(&rows).Error
	allStats := map[uint]relay.RuleStats{}
	if s.relay != nil {
		allStats = s.relay.AllStats()
	}
	for _, r := range rows {
		src, dst := byID[r.HostID], byID[r.DstHostID]
		rs := allStats[r.ID]
		rule := Rule{
			ID: r.ID, Name: r.Name, Enabled: r.Enabled,
			SrcHostID: r.HostID, SrcHostName: src.Name, SrcMeshIP: src.MeshIP,
			ListenAddr: r.ListenAddr, ListenPort: r.ListenPort,
			DstHostID: r.DstHostID, DstHostName: dst.Name, DstMeshIP: dst.MeshIP,
			DstAddr: firstNonEmpty(r.DstAddr, "127.0.0.1"), DstPort: r.TargetPort,
			Protocol: r.Protocol, SourceCIDRs: r.SourceCIDRs,
			ActiveConns: rs.ActiveConns, BytesIn: rs.BytesIn, BytesOut: rs.BytesOut,
		}
		rule.Listeners = listeners[r.HostID]
		rule.Status = ruleStatus(r.Enabled, src, dst, rule.Listeners)
		// 中继 RTT 估算：入口 → 面板 → 目标，往返相加。两端都已知才算有效。
		if rttKnown[src.ID] && rttKnown[dst.ID] {
			rule.LatencyUs = rttByHost[src.ID] + rttByHost[dst.ID]
		}
		rules = append(rules, rule)
		stats.TotalRules++
		if rule.Status == portforward.StatusActive {
			stats.ActiveRules++
		}
		stats.ActiveConns += rs.ActiveConns
		stats.BytesIn += rs.BytesIn
		stats.BytesOut += rs.BytesOut
	}
	return nodes, rules, stats
}

// ruleStatus 跨主机规则的状态：入口监听是否起来 + 目标是否在线。
func ruleStatus(enabled bool, src, dst model.SshHost, listeners []portforward.ListenerStatus) string {
	if !enabled {
		return portforward.StatusDisabled
	}
	if dst.ID == 0 {
		return portforward.StatusFailed
	}
	// 目标离线时整条链路不可用，优先展示离线。
	if !dst.Local && dst.AgentStatus != "online" {
		return portforward.StatusAgentOffline
	}
	if len(listeners) == 0 {
		return portforward.StatePending
	}
	for _, ls := range listeners {
		if ls.State == portforward.StateFailed {
			return portforward.StatusFailed
		}
	}
	return portforward.StatusActive
}

func hasCap(caps, want string) bool {
	if strings.TrimSpace(caps) == "" {
		return false
	}
	for _, c := range strings.Split(caps, ",") {
		if strings.TrimSpace(c) == want {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ValidateMeshCIDR 校验一个地址是否落在组网网段内（供前端/文档自检）。
func ValidateMeshCIDR(ip string) bool {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	p, err := netip.ParsePrefix(CIDR)
	if err != nil {
		return false
	}
	return p.Contains(a)
}
