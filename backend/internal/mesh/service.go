// Package mesh 主机虚拟组网的控制面。
//
// 这里说的「组网」是**逻辑覆盖网**，不是三层隧道：
//   - 每台主机分配一个 10.10.0.0/24 内的虚拟 IP，作为跨主机转发的目标标识；
//   - 面板不做 TUN/路由注入，宿主机上 ping 不通，也不接管系统路由表；
//   - 真正的数据面是 relay 包的面板中继：两端 Agent 都出站连面板，字节流由面板透传。
//
// 因此本包只负责：虚拟 IP 分配、组网概览聚合、跨主机规则的中继准入查询。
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

// AgentExec 面板向 Agent 下发指令的能力（由 agent.Service 实现）。
type AgentExec interface {
	Exec(hostID uint, kind string, params map[string]any, timeout time.Duration) (relay.ExecResult, error)
	Online(hostID uint) bool
}

// Service 组网控制面。
type Service struct {
	db    *gorm.DB
	exec  AgentExec
	relay *relay.Service
	pf    *portforwardpanel.Service

	mu sync.Mutex // 串行化虚拟 IP 分配，保证唯一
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
func (s *Service) EnsureAllMeshIPs() {
	var hosts []model.SshHost
	if err := s.db.Select("id", "mesh_ip").Where("mesh_ip = ''").Find(&hosts).Error; err != nil {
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
}

// Rule 跨主机转发规则（含运行态）。
type Rule struct {
	ID          uint                         `json:"id"`
	Name        string                       `json:"name"`
	Enabled     bool                         `json:"enabled"`
	SrcHostID   uint                         `json:"srcHostId"`
	SrcHostName string                       `json:"srcHostName"`
	SrcMeshIP   string                       `json:"srcMeshIp"`
	ListenAddr  string                       `json:"listenAddr"`
	ListenPort  int                          `json:"listenPort"`
	DstHostID   uint                         `json:"dstHostId"`
	DstHostName string                       `json:"dstHostName"`
	DstMeshIP   string                       `json:"dstMeshIp"`
	DstAddr     string                       `json:"dstAddr"`
	DstPort     int                          `json:"dstPort"`
	Protocol    string                       `json:"protocol"`
	SourceCIDRs string                       `json:"sourceCidrs"`
	Status      string                       `json:"status"`
	ActiveConns int64                        `json:"activeConns"`
	BytesIn     uint64                       `json:"bytesIn"`
	BytesOut    uint64                       `json:"bytesOut"`
	Listeners   []portforward.ListenerStatus `json:"listeners,omitempty"`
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
	for _, h := range hosts {
		n := Node{
			ID: h.ID, Name: h.Name, MeshIP: h.MeshIP, PublicIP: firstNonEmpty(h.Host, h.RemoteIP),
			OS: h.OS, OSName: h.OSName, Local: h.Local, AgentCaps: h.AgentCaps,
			RelayCap: hasCap(h.AgentCaps, "relay"), AgentVer: h.AgentVersion,
		}
		n.Online = h.Local || (h.AgentStatus == "online" && s.exec != nil && s.exec.Online(h.ID))
		nodes = append(nodes, n)
		stats.TotalNodes++
		if n.Online {
			stats.OnlineNodes++
		}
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
