// Package agent 主机防火墙控制面：策略/规则持久化、应用编排、确认与回滚。
//
// 面板是规则事实源；执行器分工：
//   - 远程主机：zjagent 通过 WS RPC（fw.apply/fw.confirm/...）把完整规则集落到内核；
//   - 本机（单容器部署）：面板进程直接调用 runner 操作宿主内核 inet zjpanel（需 NET_ADMIN）。
//
// 一次 apply 即「保存 + 下发」。启用时按版本选择自动或手动确认，
// 可在确认前核验已保存的站点；超时未确认由执行器自动回滚。
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/firewall/runner"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
)

// FirewallConfig 面板侧的期望配置。
type FirewallConfig struct {
	Policy       model.HostFirewallPolicy `json:"policy"`
	Rules        []model.HostFirewallRule `json:"rules"`
	ProxiedPorts []int                    `json:"proxiedPorts,omitempty"`
}

// FirewallState 面板合并后的状态：DB 期望 + 执行器实际。
type FirewallState struct {
	PreviousManagementRestricted bool                     `json:"previousManagementRestricted,omitempty"`
	PanelPort                    int                      `json:"panelPort"` // 仅本机或与面板同机时非零
	Advanced                     bool                     `json:"advanced"`
	Online                       bool                     `json:"online"`
	Local                        bool                     `json:"local"`
	Policy                       model.HostFirewallPolicy `json:"policy"`
	Rules                        []model.HostFirewallRule `json:"rules"`
	ProxiedPorts                 []int                    `json:"proxiedPorts"`
	PortForwardAllows            []PortForwardAllow       `json:"portForwardAllows"`
	Agent                        map[string]any           `json:"agent"`
}

// PortForwardAllow 端口转发的入口端口。前置防火墙的 pf_allow 子链会独立放行它们，
// 不经过公网白名单；必须显式展示，否则「默认拒绝 + 白名单」会被误读成所有入站都受控。
type PortForwardAllow struct {
	Name           string   `json:"name"`
	ListenAddr     string   `json:"listenAddr"`
	ListenPort     int      `json:"listenPort"`
	Protocol       string   `json:"protocol"`
	SourceCIDRs    []string `json:"sourceCidrs"`
	OpenToInternet bool     `json:"openToInternet"`
}

// FirewallApplyRequest 一键应用请求（保存 + 下发合并）。
type FirewallApplyRequest struct {
	Settings          *firewall.Settings `json:"settings"`
	BaseRevision      *int64             `json:"baseRevision"`
	RestoreRevision   int64              `json:"restoreRevision"`
	ManagementAck     bool               `json:"managementAck"`
	Enabled           bool               `json:"enabled"`
	ConfirmTimeoutSec int                `json:"confirmTimeoutSec"`
	Force             bool               `json:"force"`
	AllowConflict     bool               `json:"allowConflict"`
	Rules             []firewall.Rule    `json:"rules"`
}

func (s *Service) ensureFirewallPolicy(hostID uint) (*model.HostFirewallPolicy, error) {
	var p model.HostFirewallPolicy
	err := s.db.First(&p, "host_id = ?", hostID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		p = model.HostFirewallPolicy{
			HostID: hostID, Enabled: false, ConfirmTimeoutSec: firewall.DefaultConfirmTimeout,
			Status: firewall.StatusDisabled,
		}
		if err := s.db.Create(&p).Error; err != nil {
			return nil, err
		}
		return &p, nil
	}
	if err != nil {
		return nil, err
	}
	if p.ConfirmTimeoutSec <= 0 {
		p.ConfirmTimeoutSec = firewall.DefaultConfirmTimeout
	}
	if p.Status == "" {
		p.Status = firewall.StatusDisabled
	}
	return &p, nil
}

// GetFirewallConfig 读取（必要时初始化）主机防火墙配置。
func (s *Service) GetFirewallConfig(hostID uint) (*FirewallConfig, error) {
	pol, err := s.ensureFirewallPolicy(hostID)
	if err != nil {
		return nil, err
	}
	var rules []model.HostFirewallRule
	if err := s.db.Where("host_id = ?", hostID).Order("sort_order, id").Find(&rules).Error; err != nil {
		return nil, err
	}
	if rules == nil {
		rules = []model.HostFirewallRule{}
	}
	return &FirewallConfig{Policy: *pol, Rules: rules, ProxiedPorts: s.proxiedPorts()}, nil
}

// 同主机的状态读取也会回写版本；与下发串行，避免迟到的状态覆盖新的确认。
func (s *Service) lockFirewall(hostID uint) func() {
	v, _ := s.fwLocks.LoadOrStore(hostID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// localRunner 本机容器内执行器（惰性初始化，状态文件落在数据目录，容器重建不丢）。
func (s *Service) localRunner() *runner.Runner {
	s.fwLocalOnce.Do(func() {
		r := runner.New(filepath.Join(s.cfg.DataDir, "host-firewall.json"))
		r.LegacyLog = func(format string, args ...any) { slog.Info(fmt.Sprintf(format, args...)) }
		r.AfterRollback = s.refreshPortForwardAllows
		s.fwLocal = r
	})
	return s.fwLocal
}

// RestoreLocalFirewall 面板启动时恢复本机已确认规则；未确认变更先回滚。
func (s *Service) RestoreLocalFirewall() {
	s.localRunner().RestoreOnBoot()
}

func (s *Service) hostLocal(hostID uint) (bool, error) {
	h, err := s.firewallTarget(hostID)
	if err != nil {
		return false, fmt.Errorf("主机不存在")
	}
	return h.Local, nil
}

// firewallMinAgentVersion 新版规则集与 WS RPC 的最低 Agent 版本。
const firewallMinAgentVersion = "1.0.66"

func (s *Service) checkFirewallAgentVersion(hostID uint) error {
	if !s.Supports(hostID, "firewall") {
		return fmt.Errorf("当前系统暂不支持主机防火墙托管（仅 Linux Agent）")
	}
	// 开发版（buildinfo 未注入 x.y.z）不做闸门，避免本地开发被自己拦住。
	if !strings.Contains(buildinfo.Version, ".") {
		return nil
	}
	if versionNewer(firewallMinAgentVersion, buildinfo.Version) {
		return fmt.Errorf("面板版本 %s 低于前置云防火墙所需的 v%s，请先升级面板", buildinfo.Version, firewallMinAgentVersion)
	}
	var h model.SshHost
	if err := s.db.Select("agent_version").First(&h, hostID).Error; err != nil {
		return nil
	}
	ver := strings.TrimSpace(h.AgentVersion)
	if ver == "" || ver == "内置" {
		return nil
	}
	if versionNewer(firewallMinAgentVersion, ver) {
		return fmt.Errorf("Agent 版本 %s 过旧：前置云防火墙需要 v%s 及以上。请先在主机概览升级 Agent，再应用规则", ver, firewallMinAgentVersion)
	}
	return nil
}

// ApplyFirewall 保存规则并下发；一次操作完成 apply，返回新 revision 与执行器状态。
func (s *Service) ApplyFirewall(hostID uint, req FirewallApplyRequest) (map[string]any, error) {
	defer s.lockFirewall(hostID)()
	host, err := s.firewallTarget(hostID)
	if err != nil {
		return nil, err
	}
	local := host.Local
	panelPort := 0
	if local || host.OnPanelHost {
		panelPort = s.cfg.Port
	}
	if !local && !s.Online(hostID) {
		return nil, fmt.Errorf("Agent 离线，无法应用防火墙规则")
	}
	cur, err := s.ensureFirewallPolicy(hostID)
	if err != nil {
		return nil, err
	}
	manual, err := s.prepareFirewall(cur, &req)
	if err != nil {
		return nil, err
	}
	if !local {
		if req.Enabled && !s.Supports(hostID, "firewall_v2") {
			return nil, i18n.E("network.firewall_upgrade_required", nil)
		}
		if req.Enabled && req.Settings.Custom() && !s.Supports(hostID, "firewall_v3") {
			return nil, i18n.E("network.firewall_v3_required", nil)
		}
		if err := s.checkFirewallAgentVersion(hostID); err != nil {
			return nil, err
		}
	}
	if local {
		if err := runner.Available(); err != nil {
			return nil, fmt.Errorf("本机防火墙不可用：%w", err)
		}
	}

	pol := firewall.NormalizePolicy(firewall.Policy{Enabled: req.Enabled, ConfirmTimeoutSec: req.ConfirmTimeoutSec, Settings: *req.Settings})
	if err := firewall.ValidatePolicy(pol); err != nil {
		return nil, err
	}
	rules := make([]firewall.Rule, 0, len(req.Rules))
	for i, in := range req.Rules {
		r := firewall.NormalizeRule(in)
		// 停用的历史规则允许保留不完整字段（不会下发）；启用时再严格校验。
		if r.Enabled {
			if err := firewall.ValidateRule(r); err != nil {
				return nil, fmt.Errorf("规则「%s」不合法: %w", ruleLabel(in), err)
			}
		}
		if r.ID == 0 {
			r.ID = uint(i + 1)
		}
		r.Order = (i + 1) * 10
		rules = append(rules, r)
	}

	settingsJSON, _ := json.Marshal(pol.Settings)
	newRev := cur.Revision + 1
	if newRev < 1 {
		newRev = 1
	}
	polJSON, _ := json.Marshal(pol)
	rulesJSON, _ := json.Marshal(rules)
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("host_id = ?", hostID).Delete(&model.HostFirewallRule{}).Error; err != nil {
			return err
		}
		for _, r := range rules {
			row := model.HostFirewallRule{
				HostID: hostID, Protocol: r.Proto, PortSpec: r.PortSpec,
				SourceCIDR: r.SourceCIDR, Comment: r.Comment, Enabled: r.Enabled, SortOrder: r.Order,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Updates(map[string]any{
			"enabled": pol.Enabled, "confirm_timeout_sec": pol.ConfirmTimeoutSec, "settings": string(settingsJSON),
			"revision": newRev, "status": firewall.StatusPending, "last_error": "", "dirty": true,
		}).Error; err != nil {
			return err
		}
		return tx.Create(&model.HostFirewallRevision{
			HostID: hostID, Revision: newRev, PolicyJSON: string(polJSON), RulesJSON: string(rulesJSON),
			Status: "applying", CreatedAt: time.Now(), RestoredFrom: req.RestoreRevision, ManualRequired: manual,
		}).Error
	})
	if err != nil {
		return nil, err
	}

	params := map[string]any{
		"revision": newRev, "enabled": pol.Enabled, "rules": rules,
		"confirmTimeoutSec": pol.ConfirmTimeoutSec, "panelPort": s.cfg.Port,
		// 旧执行器只用 localMode 派生面板保护端口，同机 Agent 仍经 RPC 执行。
		"localMode": panelPort != 0, "settings": pol.Settings, "force": req.Force, "allowConflict": req.AllowConflict,
	}
	var status map[string]any
	if local {
		status, err = s.localRunner().Apply(runner.Request{
			Revision: newRev, Enabled: pol.Enabled, Rules: rules,
			ConfirmTimeoutSec: pol.ConfirmTimeoutSec, PanelPort: s.cfg.Port,
			LocalMode: true, Settings: pol.Settings, Force: req.Force, AllowConflict: req.AllowConflict,
		})
	} else {
		var res *result
		res, err = s.Exec(hostID, "fw.apply", params, 60*time.Second)
		if err == nil {
			if res.OK {
				status = parseAgentStatus(res.Output)
			} else {
				err = fmt.Errorf("%s", res.Output)
			}
		}
	}
	if err == nil && (!validFirewallReport(status, newRev, pol.Enabled, "", true) || !managementApplied(status, pol, panelPort)) {
		err = i18n.E("network.firewall_unverified", nil)
	}
	if err != nil {
		s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Updates(map[string]any{
			"status": firewall.StatusFailed, "last_error": err.Error(), "dirty": true,
		})
		s.db.Model(&model.HostFirewallRevision{}).Where("host_id = ? AND revision = ?", hostID, newRev).
			Updates(map[string]any{"status": "failed", "error": err.Error()})
		return nil, err
	}
	// 本机防火墙整表重建会清空 pf_allow：立即按当前端口转发监听状态补回。
	// 远程 Agent 在 fw.apply 里做同一件事，失败会把 portForwardError 带回。
	pfErr := ""
	if local {
		if refreshErr := runner.RefreshForwardChain(status, s.refreshPortForwardAllows); refreshErr != nil {
			pfErr = refreshErr.Error()
		}
	} else if status != nil {
		pfErr = str(status["portForwardError"])
	}
	if pfErr != "" {
		if status == nil {
			status = map[string]any{}
		}
		status["portForwardError"] = pfErr
		// 端口转发端口暂时不在内核放行集合里：标记待同步，端口转发页会提示重新同步。
		s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("port_fwd_sync_required", true)
		slog.Warn("防火墙重建后刷新端口转发放行失败", "host", hostID, "err", pfErr)
	}

	now := time.Now()
	hash := managedString(status, "hash")
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.HostFirewallRevision{}).Where("host_id = ? AND revision = ?", hostID, newRev).
			Updates(map[string]any{"status": "pending", "hash": hash, "applied_at": &now, "error": ""}).Error; err != nil {
			return err
		}
		return tx.Model(&model.HostFirewallPolicy{}).Where("host_id = ? AND revision = ?", hostID, newRev).
			Updates(map[string]any{"status": firewall.StatusPending, "last_error": "", "dirty": false}).Error
	}); err != nil {
		return nil, err
	}

	// 关闭防火墙不会把人锁在门外，无需 deadman 倒计时：直接确认。
	if !pol.Enabled {
		confirmed, err := s.confirmFirewallLocked(hostID, local, newRev, false)
		if err != nil {
			return nil, err
		}
		status = confirmed
		if pfErr != "" {
			status["portForwardError"] = pfErr
		}
	}

	cfg, err := s.GetFirewallConfig(hostID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"manualRequired": manual, "revision": newRev, "agent": status, "policy": cfg.Policy, "rules": cfg.Rules}, nil
}

// validFirewallReport 不把缺字段的旧回执、仅 HTTP 成功或仅版本匹配当作内核已核验。
func validFirewallReport(status map[string]any, revision int64, enabled bool, hash string, pending bool) bool {
	m, _ := status["managed"].(map[string]any)
	if revision <= 0 || int64(numOf(m["revision"])) != revision || m["enabled"] != enabled ||
		status["drift"] != false || status["nftAvailable"] != true || boolOf(m["panic"]) ||
		str(m["hash"]) == "" || (hash != "" && str(m["hash"]) != hash) || (enabled && !boolOf(m["protocolScoped"])) {
		return false
	}
	if pending {
		return str(m["status"]) == firewall.StatusPending && numOf(m["remainingSeconds"]) > 0
	}
	expected := firewall.StatusDisabled
	if enabled {
		expected = firewall.StatusActive
	}
	return str(m["status"]) == expected && int64(numOf(m["appliedRevision"])) == revision
}

func (s *Service) confirmRaw(hostID uint, local bool, revision int64, hash string) (map[string]any, error) {
	if local {
		return s.localRunner().ConfirmHash(revision, hash)
	}
	res, err := s.Exec(hostID, "fw.confirm", map[string]any{"revision": revision, "hash": hash}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, fmt.Errorf("%s", res.Output)
	}
	return parseAgentStatus(res.Output), nil
}

// confirmFirewallLocked 只确认面板当前期望版本，不能用执行器最新回执代替下发时保存的哈希。
func (s *Service) confirmFirewallLocked(hostID uint, local bool, revision int64, manual bool) (map[string]any, error) {
	pol, err := s.ensureFirewallPolicy(hostID)
	if err != nil {
		return nil, err
	}
	if revision == 0 {
		revision = pol.Revision
	}
	if revision <= 0 || revision != pol.Revision {
		return nil, i18n.E("network.firewall_unverified", nil)
	}
	if pol.Enabled && !local && !s.Supports(hostID, "firewall_v2") {
		return nil, i18n.E("network.firewall_upgrade_required", nil)
	}
	var row model.HostFirewallRevision
	if err := s.db.First(&row, "host_id = ? AND revision = ?", hostID, revision).Error; err != nil {
		return nil, err
	}
	if row.Hash == "" || (row.Status != "pending" && row.Status != "confirmed") {
		return nil, i18n.E("network.firewall_unverified", nil)
	}
	if row.Status == "pending" && pol.Enabled {
		if row.ManualRequired && !manual {
			return nil, i18n.E("network.firewall_manual_required", nil)
		}
		if pol.Settings.CheckSiteID != 0 {
			if err := s.checkFirewallSite(&row, pol.Settings.CheckSiteID); err != nil {
				return nil, err
			}
		}
	}
	status, err := s.confirmRaw(hostID, local, revision, row.Hash)
	if err != nil {
		return nil, err
	}
	if !validFirewallReport(status, revision, pol.Enabled, row.Hash, false) {
		return nil, i18n.E("network.firewall_unverified", nil)
	}
	if err := s.syncFirewallRevision(hostID, status); err != nil {
		return nil, err
	}
	return status, nil
}

// ConfirmFirewall 确认当前 pending 版本，取消 deadman 回滚。
func (s *Service) ConfirmFirewall(hostID uint, revision int64) (map[string]any, error) {
	return s.ConfirmFirewallChange(hostID, revision, false)
}

func (s *Service) ConfirmFirewallChange(hostID uint, revision int64, manual bool) (map[string]any, error) {
	if manual && revision <= 0 {
		return nil, i18n.E("network.firewall_unverified", nil)
	}
	defer s.lockFirewall(hostID)()
	local, err := s.hostLocal(hostID)
	if err != nil {
		return nil, err
	}
	if !local && !s.Online(hostID) {
		return nil, fmt.Errorf("Agent 离线，无法确认")
	}
	return s.confirmFirewallLocked(hostID, local, revision, manual)
}

// RollbackFirewall 立即回滚到应用前现场。
func (s *Service) RollbackFirewall(hostID uint) (map[string]any, error) {
	defer s.lockFirewall(hostID)()
	local, err := s.hostLocal(hostID)
	if err != nil {
		return nil, err
	}
	var status map[string]any
	if local {
		status, err = s.localRunner().Rollback()
		if err == nil {
			if refreshErr := runner.RefreshForwardChain(status, s.refreshPortForwardAllows); refreshErr != nil {
				status["portForwardError"] = refreshErr.Error()
			}
		}
	} else {
		if !s.Online(hostID) {
			return nil, fmt.Errorf("Agent 离线，无法回滚")
		}
		var res *result
		res, err = s.Exec(hostID, "fw.rollback", nil, 30*time.Second)
		if err == nil {
			if res.OK {
				status = parseAgentStatus(res.Output)
			} else {
				err = fmt.Errorf("%s", res.Output)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	s.db.Model(&model.HostFirewallRevision{}).Where("host_id = ? AND status IN ?", hostID, []string{"pending", "applying"}).
		Updates(map[string]any{"status": "rolled_back", "error": "手动回滚"})
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Updates(map[string]any{
		"status": firewall.StatusRolledBack, "dirty": true, "last_error": "已手动回滚，需重新应用",
	})
	return status, nil
}

// TakeoverFirewall 停用 ufw/firewalld，为前置防火墙清场。
func (s *Service) TakeoverFirewall(hostID uint, force bool) (string, *FirewallState, error) {
	local, err := s.hostLocal(hostID)
	if err != nil {
		return "", nil, err
	}
	if local {
		status, _ := s.FirewallState(hostID)
		return "本机容器模式无法接管宿主机 ufw/firewalld：请在宿主机执行 ufw disable 或 systemctl stop firewalld 后重试。", status, nil
	}
	if !s.Online(hostID) {
		return "", nil, fmt.Errorf("Agent 离线，无法接管")
	}
	res, err := s.Exec(hostID, "fw.takeover", map[string]any{"force": force}, 60*time.Second)
	if err != nil {
		return "", nil, err
	}
	status, _ := s.FirewallState(hostID)
	return res.Output, status, func() error {
		if res.OK {
			return nil
		}
		return fmt.Errorf("%s", res.Output)
	}()
}

// PanicFirewall 应急清空独立表并停用（面板再次应用可恢复）。
func (s *Service) PanicFirewall(hostID uint) (string, error) {
	defer s.lockFirewall(hostID)()
	local, err := s.hostLocal(hostID)
	if err != nil {
		return "", err
	}
	var output string
	if local {
		output, err = s.localRunner().Panic()
	} else {
		if !s.Online(hostID) {
			return "", fmt.Errorf("Agent 离线，无法执行")
		}
		var res *result
		res, err = s.Exec(hostID, "fw.panic", nil, 30*time.Second)
		if err == nil {
			output = res.Output
			if !res.OK {
				err = fmt.Errorf("%s", res.Output)
			}
		}
	}
	if err != nil {
		return output, err
	}
	s.db.Model(&model.HostFirewallRevision{}).Where("host_id = ? AND status = ?", hostID, "pending").
		Updates(map[string]any{"status": "rolled_back", "error": "panic 停用"})
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Updates(map[string]any{
		"enabled": false, "status": firewall.StatusDisabled, "dirty": true, "last_error": "",
	})
	return output, nil
}

// BanIP 下发动态封禁：本机直接写 runner，远程走 zjagent RPC。
func (s *Service) BanIP(hostID uint, ip string, seconds int) (output string, resultErr error) {
    defer func(){if resultErr==nil{s.recordManualBan(hostID,ip,seconds,"manual_ban")}}()
	local, err := s.hostLocal(hostID)
	if err != nil {
		return "", err
	}
	if local {
		return s.localRunner().AddBan(ip, seconds)
	}
	if !s.Online(hostID) {
		return "", fmt.Errorf("Agent 离线，无法下发封禁")
	}
	res, err := s.Exec(hostID, "ban_ip", map[string]any{"ip": ip, "seconds": seconds}, 30*time.Second)
	if err != nil {
		return "", err
	}
	if !res.OK {
		return "", fmt.Errorf("%s", res.Output)
	}
	return res.Output, nil
}

// UnbanIP 解除动态封禁。
func (s *Service) UnbanIP(hostID uint, ip string) (output string, resultErr error) {
    defer func(){if resultErr==nil{s.recordManualBan(hostID,ip,0,"manual_unban")}}()
	local, err := s.hostLocal(hostID)
	if err != nil {
		return "", err
	}
	if local {
		return s.localRunner().RemoveBan(ip)
	}
	if !s.Online(hostID) {
		return "", fmt.Errorf("Agent 离线，无法解封")
	}
	res, err := s.Exec(hostID, "unban_ip", map[string]any{"ip": ip}, 30*time.Second)
	if err != nil {
		return "", err
	}
	if !res.OK {
		return "", fmt.Errorf("%s", res.Output)
	}
	return res.Output, nil
}

// FirewallRevisions 应用历史（倒序）。
func (s *Service) FirewallRevisions(hostID uint, limit int) ([]model.HostFirewallRevision, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var out []model.HostFirewallRevision
	err := s.db.Where("host_id = ?", hostID).Order("created_at desc").Limit(limit).Find(&out).Error
	if out == nil {
		out = []model.HostFirewallRevision{}
	}
	return out, err
}

// FirewallState 合并 DB 期望与执行器实际状态；离线时仍返回配置供页面编辑。
func (s *Service) FirewallState(hostID uint) (*FirewallState, error) {
	defer s.lockFirewall(hostID)()
	cfg, err := s.GetFirewallConfig(hostID)
	if err != nil {
		return nil, err
	}
	host, err := s.firewallTarget(hostID)
	if err != nil {
		return nil, err
	}
	local := host.Local
	online := local || s.Online(hostID)
	out := &FirewallState{
		Online: online, Local: local, Policy: cfg.Policy, Rules: cfg.Rules,
		ProxiedPorts: cfg.ProxiedPorts, PortForwardAllows: s.portForwardAllows(hostID), Agent: map[string]any{},
	}
	if local || host.OnPanelHost {
		out.PanelPort = s.cfg.Port
	}
	out.Advanced = local || s.Supports(hostID, "firewall_v3")
	if !online {
		out.Agent["managed"] = map[string]any{"status": "unknown"}
		out.Agent["backend"] = "none"
		out.Agent["active"] = false
		withAgentMeta(out.Agent, "", false)
		return out, nil
	}
	var status map[string]any
	if local {
		status = s.localRunner().Status(runner.StatusOpts{PanelPort: s.cfg.Port, LocalMode: true})
	} else {
		res, execErr := s.Exec(hostID, "fw.status", nil, 30*time.Second)
		if execErr != nil {
			out.Agent["statusError"] = execErr.Error()
			withAgentMeta(out.Agent, s.agentVersion(hostID), false)
			return out, nil
		}
		if !res.OK {
			out.Agent["statusError"] = res.Output
			withAgentMeta(out.Agent, s.agentVersion(hostID), false)
			return out, nil
		}
		status = parseAgentStatus(res.Output)
	}
	if status == nil {
		status = map[string]any{}
	}
	out.Agent = status
	withAgentMeta(out.Agent, s.agentVersion(hostID), local)
	out.Agent["upgradeRequired"] = !local && !s.Supports(hostID, "firewall_v2")
	if err := s.syncFirewallRevision(hostID, out.Agent); err != nil {
		return nil, err
	}
	// 同一次查询就返回对账后的策略；不能让界面再等下一次轮询。
	if err := s.db.First(&out.Policy, "host_id = ?", hostID).Error; err != nil {
		return nil, err
	}
	if out.Policy.Status != firewall.StatusPending {
		out.PreviousManagementRestricted = s.previousManagementRestricted(&out.Policy)
	}
	return out, nil
}

func (s *Service) agentVersion(hostID uint) string {
	var host model.SshHost
	if err := s.db.Select("agent_version").First(&host, hostID).Error; err == nil {
		return host.AgentVersion
	}
	return ""
}

// withAgentMeta 返回版本信息，前端据此提示升级。
func withAgentMeta(m map[string]any, ver string, local bool) {
	m["version"] = ver
	m["panelVersion"] = buildinfo.Version
	m["minVersion"] = firewallMinAgentVersion
	m["local"] = local
	m["outdated"] = !local && ver != "" && ver != "内置" && versionNewer(firewallMinAgentVersion, ver)
}

// syncFirewallRevision 把执行器的 pending/active/rolled_back 同步回面板历史与策略状态，
// 包括 deadman 自动回滚这种没有 HTTP 请求触发的状态变化。
func (s *Service) syncFirewallRevision(hostID uint, status map[string]any) error {
	m, _ := status["managed"].(map[string]any)
	rev := int64(numOf(m["revision"]))
	pol, err := s.ensureFirewallPolicy(hostID)
	if err != nil || pol.Revision == 0 {
		return err
	}
	// 旧回执不能替新版本清 dirty，更不能把失败、重装或换绑后的期望规则标为已生效。
	markDirty := func() error {
		if pol.Dirty {
			return nil
		}
		return s.db.Model(pol).Update("dirty", true).Error
	}
	if rev != pol.Revision || boolOf(m["panic"]) {
		return markDirty()
	}
	before := *pol
	var row model.HostFirewallRevision
	if err := s.db.First(&row, "host_id = ? AND revision = ?", hostID, rev).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return markDirty()
		}
		return err
	}
	st := str(m["status"])
	applied := int64(numOf(m["appliedRevision"]))
	// 兼容旧 Agent：超时、重启回滚只变更 active/disabled，revision 仍指向失败的变更。
	if (st == firewall.StatusActive || st == firewall.StatusDisabled) && m["appliedRevision"] != nil && applied < rev {
		st = firewall.StatusRolledBack
	}
	updates := map[string]any{}
	switch st {
	case firewall.StatusRolledBack, firewall.StatusFailed:
		pol.Dirty = true
		pol.LastError = str(m["lastError"])
		if st == firewall.StatusRolledBack && m["appliedRevision"] != nil && applied >= 0 && applied < rev {
			pol.AppliedRevision = applied
		}
		if row.Status != st || row.Error != pol.LastError {
			updates = map[string]any{"status": st, "error": pol.LastError, "confirmed_at": nil}
		}
	case firewall.StatusPending, firewall.StatusActive, firewall.StatusDisabled:
		pending := st == firewall.StatusPending
		hash := row.Hash
		// 升级时仅原地收紧旧规则。必须能从原哈希衔接，不能无条件信任不同的快照。
		if !pending && pol.Enabled && hash != "" && hash == str(m["previousHash"]) && hash != str(m["hash"]) {
			hash = str(m["hash"])
			updates["hash"] = hash
		}
		if hash == "" || !validFirewallReport(status, rev, pol.Enabled, hash, pending) {
			return markDirty()
		}
		pol.Dirty, pol.LastError = false, ""
		if pending {
			if row.Status != "pending" {
				updates["status"] = "pending"
			}
		} else {
			pol.AppliedRevision = applied
			if row.Status != "confirmed" {
				updates["status"], updates["confirmed_at"], updates["error"] = "confirmed", time.Now(), ""
			}
		}
	default:
		return markDirty()
	}
	if len(updates) == 0 && st == before.Status && pol.Dirty == before.Dirty && pol.LastError == before.LastError && pol.AppliedRevision == before.AppliedRevision {
		return nil // 稳定状态下的五秒轮询不写数据库
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		if len(updates) != 0 {
			if err := tx.Model(&row).Updates(updates).Error; err != nil {
				return err
			}
		}
		return tx.Model(pol).Where("revision = ?", rev).Updates(map[string]any{
			"status": st, "applied_revision": pol.AppliedRevision, "dirty": pol.Dirty, "last_error": pol.LastError,
		}).Error
	})
}

// ProxyPorts 返回 Nginx 已反向代理的本地端口（前端添加端口时提示无需再对外暴露）。
func (s *Service) ProxyPorts(hostID uint) ([]int, error) {
	if _, err := s.hostLocal(hostID); err != nil {
		return nil, err
	}
	return s.proxiedPorts(), nil
}

// portForwardAllows 列出启用中的端口转发入口端口，供防火墙页展示「哪些端口走 pf_allow」。
func (s *Service) portForwardAllows(hostID uint) []PortForwardAllow {
	var rows []model.PortForward
	if err := s.db.Where("host_id = ? AND enabled = ?", hostID, true).Order("id").Find(&rows).Error; err != nil {
		return []PortForwardAllow{}
	}
	out := make([]PortForwardAllow, 0, len(rows))
	for _, r := range rows {
		sources := splitSourceList(r.SourceCIDRs)
		out = append(out, PortForwardAllow{
			Name: r.Name, ListenAddr: r.ListenAddr, ListenPort: r.ListenPort, Protocol: r.Protocol,
			SourceCIDRs: sources,
			// 监听通配 + 来源不限 = 公网全开；这是唯一需要标红的组合。
			OpenToInternet: portforward.ListenAddrWildcard(r.ListenAddr) && portforward.AllowsAnySource(sources),
		})
	}
	return out
}

func splitSourceList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n'
	})
}

func (s *Service) proxiedPorts() []int {
	var sites []model.Site
	if err := s.db.Select("type", "upstream").Where("type = ? AND upstream <> ''", "proxy").Find(&sites).Error; err != nil {
		return []int{}
	}
	seen := map[int]bool{}
	out := []int{}
	for _, site := range sites {
		if port := upstreamPort(site.Upstream); port > 0 && !seen[port] {
			seen[port] = true
			out = append(out, port)
		}
	}
	sort.Ints(out)
	return out
}

func upstreamPort(upstream string) int {
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		return 0
	}
	if strings.Contains(upstream, "://") {
		upstream = upstream[strings.Index(upstream, "://")+3:]
	}
	// 去掉路径/查询/片段：https://127.0.0.1:8443/ 这类写法端口后可能跟 "/"。
	if i := strings.IndexAny(upstream, "/?#"); i >= 0 {
		upstream = upstream[:i]
	}
	if upstream == "" || strings.HasPrefix(upstream, "unix:") {
		return 0
	}
	idx := strings.LastIndex(upstream, ":")
	if idx < 0 {
		return 0
	}
	port, err := strconv.Atoi(strings.TrimSpace(upstream[idx+1:]))
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

func parseAgentStatus(out string) map[string]any {
	var v map[string]any
	if json.Unmarshal([]byte(out), &v) != nil {
		return map[string]any{"raw": out}
	}
	return v
}

func managedString(status map[string]any, key string) string {
	if m, ok := status["managed"].(map[string]any); ok {
		return str(m[key])
	}
	return ""
}

func numOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func ruleLabel(r firewall.Rule) string {
	label := r.Comment
	if label == "" {
		if r.PortSpec != "" {
			label = fmt.Sprintf("%s/%s", r.Proto, r.PortSpec)
		} else {
			label = r.SourceCIDR
		}
	}
	if label == "" {
		label = "规则"
	}
	return label
}
