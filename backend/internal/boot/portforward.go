package boot

import (
	"context"
	"path/filepath"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/portforward"
	"zjpanel/backend/internal/portforward/panel"
)

type pfAllowSyncFunc func(context.Context, []portforward.AllowRule) error

func (f pfAllowSyncFunc) SyncPortForwardAllows(ctx context.Context, rules []portforward.AllowRule) error {
	return f(ctx, rules)
}

// initPortForward 装配端口转发控制面与数据面：
//   - 本机：面板进程内 Manager 直接监听（host 网络 + NET_ADMIN）；
//   - 远程：agent.PortForwardBackend 走 zjagent WS RPC。
func initPortForward(cfg *pkg.Config, db *gorm.DB, agentSvc *agent.Service, eventBus *bus.Bus) *panel.Service {
	local := portforward.NewManager(
		filepath.Join(cfg.DataDir, "portforward-state.json"),
		pfAllowSyncFunc(agentSvc.SyncLocalPortForwardAllows),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := local.Restore(ctx); err != nil {
		// 状态损坏不应阻止面板启动；DB 期望状态会在 Startup 对账时重新下发。
		// 这里只记录，由调用方日志兜底。
		_ = err
	}
	factory := func(hostID uint, isLocal bool) (portforward.Backend, error) {
		if isLocal {
			return &portforward.LocalBackend{Manager: local}, nil
		}
		return agent.NewPortForwardBackend(agentSvc, hostID), nil
	}
	svc := panel.New(db, local, factory, eventBus, cfg.Port)
	// 本机 listener 的 target_unreachable / session_limit 进主机事件环与事件总线。
	local.SetReporter(func(ev portforward.Event) {
		var h model.SshHost
		if db.Select("id").Where("local = ?", true).First(&h).Error == nil {
			agentSvc.EmitEvent(h.ID, agent.Event{
				Kind: ev.Kind, Detail: ev.Detail, MappingID: ev.MappingID, Severity: "warning",
			})
		}
	})
	agentSvc.SetPortForwardSyncHook(func(hostID uint) { svc.OnAgentOnline(hostID) })
	agentSvc.SetPortForwardRefreshHook(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return local.SyncAllows(ctx)
	})
	return svc
}
