package boot

import (
	"context"
	"log/slog"
	"net/netip"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/mesh"
	"zjpanel/backend/internal/meshtun"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
	"zjpanel/backend/internal/relay"
)

// initMesh 装配虚拟组网：mesh 控制面 + relay 中继数据面 + meshtun 三层隧道。
//
// 三者互相引用（relay 靠 mesh 做准入，meshtun 也靠 mesh 做准入与路由反查，
// mesh 靠它们出统计），因此分步装配再回填。
func initMesh(db *gorm.DB, agentSvc *agent.Service, portFwdSvc *portforwardpanel.Service) (*mesh.Service, *meshtun.Service) {
	exec := agentExecAdapter{svc: agentSvc}
	meshSvc := mesh.New(db, exec)
	meshSvc.SetPortForward(portFwdSvc)

	relaySvc := relay.NewService(exec, meshSvc)
	meshSvc.SetRelay(relaySvc)

	// 隧道数据面：面板侧只做「按目的地址查表转发」，准入与路由反查都回问 mesh。
	tunSvc := meshtun.New(tunnelLookupAdapter{svc: meshSvc})
	meshSvc.SetTunnelRouter(tunnelRouterAdapter{svc: tunSvc})

	// 本机作为入口时没有 Agent 进程：跨主机规则的上游由面板中继代为连接。
	// 本机规则（Relay == nil）仍走直连，行为不变。
	if lm := portFwdSvc.LocalManager(); lm != nil {
		lm.SetDialer(localRelayDialer{svc: relaySvc, localHostID: localHostID(db)})
	}

	// Agent 上线：补虚拟 IP + 对账它作为入口的跨主机规则。
	agentSvc.SetAgentOnlineHook(func(hostID uint) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		meshSvc.OnAgentOnline(ctx, hostID)
	})
	// Agent 上报隧道状态：落库供 UI 展示。
	agentSvc.SetTunnelStatusHook(func(hostID uint, status, name, errMsg string, rx, tx uint64) {
		meshSvc.OnTunnelStatus(hostID, status, name, errMsg, rx, tx)
	})
	return meshSvc, tunSvc
}

// tunnelLookupAdapter 把 mesh.Service 适配成 meshtun.Lookup。
type tunnelLookupAdapter struct {
	svc *mesh.Service
}

func (a tunnelLookupAdapter) AuthorizeTunnel(hostID uint) (netip.Addr, error) {
	return a.svc.AuthorizeTunnel(hostID)
}

func (a tunnelLookupAdapter) ResolveMeshIP(addr netip.Addr) uint {
	return a.svc.ResolveMeshIP(addr)
}

// tunnelRouterAdapter 把 meshtun.Service 适配成 mesh.TunnelRouter。
type tunnelRouterAdapter struct {
	svc *meshtun.Service
}

func (a tunnelRouterAdapter) Online(hostID uint) bool { return a.svc.Online(hostID) }

func (a tunnelRouterAdapter) CloseHost(hostID uint) { a.svc.CloseHost(hostID) }

func (a tunnelRouterAdapter) StatsFor(hostID uint) (rx, tx, drops uint64, up bool, ok bool) {
	st, found := a.svc.StatsFor(hostID)
	if !found {
		return 0, 0, 0, false, false
	}
	return st.Rx, st.Tx, st.Drops, st.Up, true
}

// localHostID 返回内置「本机」伪主机 ID（不存在时返回 0）。
func localHostID(db *gorm.DB) uint {
	var h model.SshHost
	if err := db.Select("id").Where("local = ?", true).First(&h).Error; err != nil {
		return 0
	}
	return h.ID
}

// agentExecAdapter 把 agent.Service 适配成 relay.AgentExecutor。
type agentExecAdapter struct {
	svc *agent.Service
}

func (a agentExecAdapter) Online(hostID uint) bool { return a.svc.Online(hostID) }

func (a agentExecAdapter) RTT(hostID uint) int64 { return a.svc.RTT(hostID) }

func (a agentExecAdapter) Exec(hostID uint, kind string, params map[string]any, timeout time.Duration) (relay.ExecResult, error) {
	res, err := a.svc.Exec(hostID, kind, params, timeout)
	if err != nil {
		return relay.ExecResult{}, err
	}
	return relay.ExecResult{OK: res.OK, Error: res.Error}, nil
}

// meshStartup 启动时为存量主机补虚拟 IP（Agent 未上线也先分配，拓扑才能展示）。
func meshStartup(meshSvc *mesh.Service) {
	meshSvc.EnsureAllMeshIPs()
	meshSvc.ResetIndex() // 地址可能刚补齐，索引按最新库重建
	slog.Info("虚拟组网就绪", "cidr", mesh.CIDR)
}

var _ = portforward.StatusActive
