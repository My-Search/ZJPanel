package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
)

// portfwdMinAgentVersion 端口转发 WS RPC 的最低 Agent 版本。
// 该功能随 v1.0.69 首次发布；更老的 Agent 回「未知指令」。
const portfwdMinAgentVersion = portforward.MinAgentVersion

func (s *Service) checkPortForwardAgentVersion(hostID uint) error {
	panelVersion := strings.TrimSpace(buildinfo.Version)
	if !strings.Contains(panelVersion, ".") || strings.HasSuffix(panelVersion, "-dev") {
		return nil
	}
	if versionNewer(portfwdMinAgentVersion, panelVersion) {
		return fmt.Errorf("面板版本 %s 低于端口转发所需的 v%s，请先升级面板", buildinfo.Version, portfwdMinAgentVersion)
	}
	var h model.SshHost
	if err := s.db.Select("agent_version").First(&h, hostID).Error; err != nil {
		return nil
	}
	ver := strings.TrimSpace(h.AgentVersion)
	if ver == "" || ver == "内置" {
		return nil
	}
	if strings.HasSuffix(ver, "-dev") || ver == "dev" {
		return nil
	}
	if versionNewer(portfwdMinAgentVersion, ver) {
		return fmt.Errorf("Agent 版本 %s 过旧：端口转发需要 v%s 及以上。请先在主机概览升级 Agent", ver, portfwdMinAgentVersion)
	}
	return nil
}

func (s *Service) SyncLocalPortForwardAllows(ctx context.Context, rules []portforward.AllowRule) error {
	return s.localRunner().SyncPFAllow(portforward.PFAllowScript(rules))
}

// PortForwardBackend 把端口转发 Backend 适配到 zjagent 的 WS RPC。
type PortForwardBackend struct {
	svc    *Service
	hostID uint
}

func NewPortForwardBackend(svc *Service, hostID uint) *PortForwardBackend {
	return &PortForwardBackend{svc: svc, hostID: hostID}
}

func (b *PortForwardBackend) Apply(ctx context.Context, revision int64, specs []portforward.Spec, force bool) (portforward.Status, error) {
	if !b.svc.Online(b.hostID) {
		return portforward.Status{}, portforward.ErrAgentOffline
	}
	if err := b.svc.checkPortForwardAgentVersion(b.hostID); err != nil {
		return portforward.Status{}, portforward.ErrAgentTooOld
	}
	res, err := b.svc.Exec(b.hostID, "portfwd_apply", map[string]any{
		"revision": revision,
		"specs":    specs,
		"force":    force,
	}, 15*time.Second)
	if err != nil {
		return portforward.Status{}, err
	}
	if !res.OK {
		return portforward.Status{}, fmt.Errorf("%s", res.Error)
	}
	var st portforward.Status
	if err := json.Unmarshal([]byte(res.Output), &st); err != nil {
		return portforward.Status{}, fmt.Errorf("解析 Agent 端口转发状态失败: %w", err)
	}
	if st.LastError != "" {
		return st, fmt.Errorf("%s", st.LastError)
	}
	return st, nil
}

func (b *PortForwardBackend) Status(ctx context.Context) (portforward.Status, error) {
	if !b.svc.Online(b.hostID) {
		return portforward.Status{}, portforward.ErrAgentOffline
	}
	if err := b.svc.checkPortForwardAgentVersion(b.hostID); err != nil {
		return portforward.Status{}, portforward.ErrAgentTooOld
	}
	res, err := b.svc.Exec(b.hostID, "portfwd_status", nil, 8*time.Second)
	if err != nil {
		return portforward.Status{}, err
	}
	if !res.OK {
		return portforward.Status{}, fmt.Errorf("%s", res.Error)
	}
	var st portforward.Status
	if err := json.Unmarshal([]byte(res.Output), &st); err != nil {
		return portforward.Status{}, fmt.Errorf("解析 Agent 端口转发状态失败: %w", err)
	}
	return st, nil
}
