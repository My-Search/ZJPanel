package agent

import (
	"encoding/json"
	"net"
	"net/url"
	"strings"
	"time"

	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/sitecheck"
)

// 同机只决定是否保护面板端口；执行通道仍由 Local 决定。
func (s *Service) firewallTarget(hostID uint) (model.SshHost, error) {
	var h model.SshHost
	err := s.db.Select("id", "local", "on_panel_host").First(&h, hostID).Error
	return h, err
}

type FirewallVersion struct {
	model.HostFirewallRevision
	Policy firewall.Policy `json:"policy"`
	Rules  []firewall.Rule `json:"rules"`
}

func (s *Service) FirewallVersion(hostID uint, revision int64) (*FirewallVersion, error) {
	var v FirewallVersion
	// 快照必须包含完整的 enabled 与 settings，缺字段一律视为无效，不能解释成“关闭门禁”。
	var saved struct {
		Enabled           *bool              `json:"enabled"`
		ConfirmTimeoutSec int                `json:"confirmTimeoutSec"`
		Settings          *firewall.Settings `json:"settings"`
	}
	if revision <= 0 || s.db.Where("host_id = ? AND revision = ?", hostID, revision).First(&v.HostFirewallRevision).Error != nil ||
		json.Unmarshal([]byte(v.PolicyJSON), &saved) != nil || saved.Enabled == nil || saved.Settings == nil ||
		json.Unmarshal([]byte(v.RulesJSON), &v.Rules) != nil || v.Rules == nil {
		return nil, i18n.E("network.firewall_revision_invalid", nil)
	}
	v.Policy = firewall.NormalizePolicy(firewall.Policy{
		Enabled: *saved.Enabled, ConfirmTimeoutSec: saved.ConfirmTimeoutSec, Settings: *saved.Settings,
	})
	return &v, nil
}

// 回滚后数据库保留新草稿，但此时真正保护入口的是之前的已确认版本。
// 再次应用同一草稿也可能把「仅内部网络」改回公网自动放行。
func (s *Service) previousManagementRestricted(cur *model.HostFirewallPolicy) bool {
	if cur.AppliedRevision <= 0 || cur.AppliedRevision == cur.Revision {
		return false
	}
	v, err := s.FirewallVersion(cur.HostID, cur.AppliedRevision)
	return err != nil || (v.Policy.Enabled && v.Policy.Settings.Custom())
}

// 必须在主机锁内还原快照，不能信任客户端回传的规则。只复制期望配置，重新探测当前机器。
func (s *Service) prepareFirewall(cur *model.HostFirewallPolicy, req *FirewallApplyRequest) (bool, error) {
	if (req.BaseRevision != nil && *req.BaseRevision != cur.Revision) || (req.RestoreRevision != 0 && req.BaseRevision == nil) {
		return false, i18n.E("network.firewall_stale", nil)
	}
	if cur.Status == firewall.StatusPending && !cur.Dirty && !req.Force {
		return false, i18n.E("network.firewall_pending", nil)
	}
	if req.RestoreRevision != 0 {
		v, err := s.FirewallVersion(cur.HostID, req.RestoreRevision)
		if err != nil || v.Status != "confirmed" {
			return false, i18n.E("network.firewall_revision_invalid", nil)
		}
		req.Settings, req.Enabled, req.ConfirmTimeoutSec, req.Rules = &v.Policy.Settings, v.Policy.Enabled, v.Policy.ConfirmTimeoutSec, v.Rules
	}
	// 管理策略必须随请求显式提交（或来自恢复快照），不能用草稿中的旧值静默补齐。
	if req.Settings == nil {
		return false, i18n.E("network.firewall_management_invalid", nil)
	}
	settings, err := req.Settings.Normalize()
	if err != nil {
		return false, i18n.E("network.firewall_management_invalid", nil)
	}
	req.Settings = &settings
	changed := cur.Settings.SSH != settings.SSH || cur.Settings.Panel != settings.Panel
	reviewManagement := changed || req.Enabled && (settings.Custom() || s.previousManagementRestricted(cur))
	if reviewManagement && !req.ManagementAck {
		return false, i18n.E("network.firewall_management_ack", nil)
	}
	if req.Enabled && settings.CheckSiteID != 0 {
		if _, _, err := s.firewallSite(settings.CheckSiteID); err != nil {
			return false, err
		}
	}
	return req.Enabled && (settings.ManualConfirm || reviewManagement || req.RestoreRevision != 0), nil
}

// 核对执行器收到的管理策略，而不是仅凭版本号或能力声明确认。
// v2 不回传完整快照，但能证明面板端口已进入自动保护集合。
func managementApplied(status map[string]any, p firewall.Policy, panelPort int) bool {
	if !p.Enabled {
		return true
	}
	effective, _ := status["effective"].(map[string]any)
	if effective != nil || p.Settings.Custom() {
		var applied firewall.Settings
		data, err := json.Marshal(effective["settings"])
		if err != nil || effective["settings"] == nil || json.Unmarshal(data, &applied) != nil || applied != p.Settings ||
			effective["panelPort"] == nil || numOf(effective["panelPort"]) != panelPort {
			return false
		}
	}
	if panelPort == 0 || p.Settings.Panel.Mode != firewall.AccessAuto {
		return true
	}
	managed, _ := status["managed"].(map[string]any)
	ports, _ := managed["protectedTcpPorts"].([]any)
	for _, port := range ports {
		if numOf(port) == panelPort && boolOf(managed["protectedKnown"]) {
			return true
		}
	}
	return false
}

// 复用网站模块的状态码、响应正文、TLS 和超时判断；只接受已保存的站点 ID。
type FirewallSiteChecker interface {
	TestFresh(model.Site, model.SiteCheckConfig) sitecheck.Result
}

func (s *Service) SetFirewallSiteChecker(check FirewallSiteChecker) { s.fwCheck = check }

func checkTarget(target string) bool {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip := net.ParseIP(host)
	return host != "localhost" && !ip.IsLoopback() && !ip.IsUnspecified()
}

type FirewallSite struct {
	ID     uint   `json:"id"`
	Domain string `json:"domain"`
}

func (s *Service) FirewallSites() ([]FirewallSite, error) {
	var rows []struct {
		ID                uint
		Domain, TargetURL string
	}
	err := s.db.Table("sites").Select("sites.id, sites.domain, c.target_url").Joins("JOIN site_check_configs c ON c.site_id = sites.id").Where("c.enabled = ? AND c.target_url <> ''", true).Order("sites.domain").Scan(&rows).Error
	sites := []FirewallSite{}
	for _, row := range rows {
		if checkTarget(row.TargetURL) {
			sites = append(sites, FirewallSite{ID: row.ID, Domain: row.Domain})
		}
	}
	return sites, err
}

func (s *Service) firewallSite(id uint) (model.Site, model.SiteCheckConfig, error) {
	var site model.Site
	var cfg model.SiteCheckConfig
	if s.fwCheck == nil || s.db.First(&site, id).Error != nil || s.db.First(&cfg, "site_id = ?", id).Error != nil || !cfg.Enabled || !checkTarget(cfg.TargetURL) {
		return site, cfg, i18n.E("network.firewall_site_missing", nil)
	}
	return site, cfg, nil
}

// 在撤销执行器定时器之前执行。失败只记录本次结果，保留倒计时，允许重试或立即回滚。
func (s *Service) checkFirewallSite(row *model.HostFirewallRevision, id uint) error {
	site, cfg, err := s.firewallSite(id)
	if err != nil {
		return err
	}
	result := s.fwCheck.TestFresh(site, cfg)
	if err := s.db.Model(row).Updates(map[string]any{"check_status": result.Status, "check_code": result.Code, "checked_at": time.Now()}).Error; err != nil {
		return err
	}
	if result.Status != sitecheck.StatusOnline {
		return i18n.E("network.firewall_check_failed", nil)
	}
	return nil
}
