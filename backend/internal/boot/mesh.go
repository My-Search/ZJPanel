package boot

import (
	"context"
	"log/slog"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/mesh"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
	"zjpanel/backend/internal/relay"
)

// initMesh 装配虚拟组网：mesh 控制面 + relay 中继数据面。
//
// 两者互相引用（relay 靠 mesh 做准入查询，mesh 靠 relay 出统计与中继服务），
// 因此分两步：先建 mesh，再建 relay，最后回填。
func initMesh(db *gorm.DB, agentSvc *agent.Service, portFwdSvc *portforwardpanel.Service) *mesh.Service {
	exec := agentExecAdapter{svc: agentSvc}
	meshSvc := mesh.New(db, exec)
	meshSvc.SetPortForward(portFwdSvc)

	relaySvc := relay.NewService(exec, meshSvc)
	meshSvc.SetRelay(relaySvc)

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
	return meshSvc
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
	slog.Info("虚拟组网就绪", "cidr", mesh.CIDR)
}

var _ = portforward.StatusActive
