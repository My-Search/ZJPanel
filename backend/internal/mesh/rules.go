package mesh

import (
	"context"
	"fmt"
	"log/slog"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
)

// RuleInput 跨主机规则的创建/更新输入（HTTP 层已解包）。
type RuleInput struct {
	Name        string
	ListenAddr  string
	ListenPort  int
	DstAddr     string
	DstPort     int
	Protocol    string
	SourceCIDRs []string
	RiskAck     bool
}

// OverviewView GET /api/mesh 的响应体。
type OverviewView struct {
	CIDR        string `json:"cidr"`
	PanelMeshIP string `json:"panelMeshIp"`
	Nodes       []Node `json:"nodes"`
	Rules       []Rule `json:"rules"`
	Stats       Stats  `json:"stats"`
}

// Overview 组装组网总览。端口转发运行态由 PortForward 服务提供。
func (s *Service) Overview(ctx context.Context, pf *portforwardpanel.Service) (*OverviewView, error) {
	listeners := map[uint][]portforward.ListenerStatus{}
	if pf != nil {
		var hosts []model.SshHost
		if err := s.db.Select("id").Find(&hosts).Error; err == nil {
			for _, h := range hosts {
				view, err := pf.List(ctx, h.ID)
				if err != nil || view == nil {
					continue
				}
				var ls []portforward.ListenerStatus
				for _, it := range view.Items {
					ls = append(ls, it.Runtime.Listeners...)
				}
				listeners[h.ID] = ls
			}
		}
	}
	nodes, rules, stats := s.OverviewRaw(listeners)
	return &OverviewView{
		CIDR: CIDR, PanelMeshIP: panelMeshIP,
		Nodes: nodes, Rules: rules, Stats: stats,
	}, nil
}

// CreateRule 创建一条跨主机转发规则：落到 port_forwards 表并立即下发入口主机。
func (s *Service) CreateRule(ctx context.Context, srcHostID, dstHostID uint, in RuleInput) (*portforwardpanel.Item, error) {
	if s.pf == nil {
		return nil, fmt.Errorf("端口转发服务未装配")
	}
	if srcHostID == 0 || dstHostID == 0 {
		return nil, fmt.Errorf("入口主机与目标主机都必填")
	}
	if srcHostID == dstHostID {
		return nil, fmt.Errorf("入口主机与目标主机不能相同")
	}
	req := portforwardpanel.CreateRequest{
		Name: in.Name, ListenAddr: firstNonEmpty(in.ListenAddr, "0.0.0.0"), ListenPort: in.ListenPort,
		Protocol: firstNonEmpty(in.Protocol, "tcp"),
		// 跨主机规则的目标地址由面板按目标主机虚拟 IP 填充，TargetPort 即目标本地端口。
		TargetPort: in.DstPort, SourceCIDRs: in.SourceCIDRs, RiskAck: in.RiskAck,
		DstHostID: dstHostID, DstAddr: firstNonEmpty(in.DstAddr, "127.0.0.1"),
	}
	return s.pf.Create(ctx, srcHostID, req)
}

// UpdateRule 更新一条跨主机规则（入口主机按 id 定位）。
func (s *Service) UpdateRule(ctx context.Context, id, srcHostID, dstHostID uint, in RuleInput) (*portforwardpanel.Item, error) {
	if s.pf == nil {
		return nil, fmt.Errorf("端口转发服务未装配")
	}
	if srcHostID == 0 {
		// 未显式给出入口主机时按规则反查，便于前端只传规则 ID。
		var r model.PortForward
		if err := s.db.Select("host_id").First(&r, id).Error; err != nil {
			return nil, fmt.Errorf("规则不存在")
		}
		srcHostID = r.HostID
	}
	if srcHostID == dstHostID {
		return nil, fmt.Errorf("入口主机与目标主机不能相同")
	}
	req := portforwardpanel.CreateRequest{
		Name: in.Name, ListenAddr: firstNonEmpty(in.ListenAddr, "0.0.0.0"), ListenPort: in.ListenPort,
		Protocol: firstNonEmpty(in.Protocol, "tcp"), TargetPort: in.DstPort,
		SourceCIDRs: in.SourceCIDRs, RiskAck: in.RiskAck,
		DstHostID: dstHostID, DstAddr: firstNonEmpty(in.DstAddr, "127.0.0.1"),
	}
	return s.pf.Update(ctx, srcHostID, id, req)
}

// ToggleRule 启停一条跨主机规则。
func (s *Service) ToggleRule(ctx context.Context, srcHostID, id uint) (*portforwardpanel.Item, error) {
	if s.pf == nil {
		return nil, fmt.Errorf("端口转发服务未装配")
	}
	if srcHostID == 0 {
		var r model.PortForward
		if err := s.db.Select("host_id").First(&r, id).Error; err != nil {
			return nil, fmt.Errorf("规则不存在")
		}
		srcHostID = r.HostID
	}
	return s.pf.Toggle(ctx, srcHostID, id)
}

// DeleteRule 删除一条跨主机规则。
func (s *Service) DeleteRule(ctx context.Context, srcHostID, id uint) error {
	if s.pf == nil {
		return fmt.Errorf("端口转发服务未装配")
	}
	if srcHostID == 0 {
		var r model.PortForward
		if err := s.db.Select("host_id").First(&r, id).Error; err != nil {
			return fmt.Errorf("规则不存在")
		}
		srcHostID = r.HostID
	}
	return s.pf.Delete(ctx, srcHostID, id)
}

// ResyncAll 备份恢复后强制所有主机重新对账。
func (s *Service) ResyncAll(ctx context.Context) error {
	if s.pf == nil {
		return nil
	}
	var hosts []model.SshHost
	if err := s.db.Find(&hosts).Error; err != nil {
		return err
	}
	for _, h := range hosts {
		if err := s.pf.ForceSync(ctx, h.ID); err != nil {
			slog.Warn("组网规则对账失败", "host", h.ID, "err", err)
		}
	}
	return nil
}

// OnAgentOnline Agent 上线后：补虚拟 IP + 对账它作为入口的规则。
func (s *Service) OnAgentOnline(ctx context.Context, hostID uint) {
	if _, err := s.EnsureMeshIP(hostID); err != nil {
		slog.Warn("上线分配组网 IP 失败", "host", hostID, "err", err)
	}
	if s.pf != nil {
		if err := s.pf.SyncHost(ctx, hostID); err != nil {
			slog.Warn("组网规则对账失败", "host", hostID, "err", err)
		}
	}
}

// RemoveHost 主机被删除时清理其虚拟 IP，并删除它作为入口的规则。
func (s *Service) RemoveHost(hostID uint) {
	var rules []model.PortForward
	if err := s.db.Where("host_id = ?", hostID).Find(&rules).Error; err == nil {
		for _, r := range rules {
			if s.pf != nil {
				_ = s.pf.Delete(context.Background(), hostID, r.ID)
			}
		}
	}
	s.ReleaseMeshIP(hostID)
}

// SupportsRelay 判断 caps 是否含 relay（供 HTTP 层展示目标可选性）。
func SupportsRelay(caps string) bool { return hasCap(caps, "relay") }
