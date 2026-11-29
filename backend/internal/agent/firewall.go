// Package agent 主机防火墙控制面：策略/规则持久化、应用编排、确认与回滚。
//
// 面板是规则事实源，Agent 只执行；每次应用生成一个 revision，Agent 侧进入
// pending，超时未确认自动回滚。面板只记录状态，不直接操作 nftables。
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/model"
)

// FirewallConfig 面板侧的期望配置。
type FirewallConfig struct {
	Policy model.HostFirewallPolicy `json:"policy"`
	Rules  []model.HostFirewallRule `json:"rules"`
}

// FirewallState 面板合并后的状态：DB 期望 + Agent 实际。
type FirewallState struct {
	Online bool                     `json:"online"`
	Policy model.HostFirewallPolicy `json:"policy"`
	Rules  []model.HostFirewallRule `json:"rules"`
	Agent  map[string]any           `json:"agent"`
}

func (s *Service) ensureFirewallPolicy(hostID uint) (*model.HostFirewallPolicy, error) {
	var p model.HostFirewallPolicy
	err := s.db.First(&p, "host_id = ?", hostID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		p = model.HostFirewallPolicy{
			HostID: hostID, Mode: firewall.ModeOverlay, DefaultInput: firewall.ActionAccept,
			DeadmanSeconds: firewall.DefaultDeadman,
		}
		if err := s.db.Create(&p).Error; err != nil {
			return nil, err
		}
		return &p, nil
	}
	if err != nil {
		return nil, err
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
	return &FirewallConfig{Policy: *pol, Rules: rules}, nil
}

// SaveFirewallPolicy 保存策略（不立即应用）。切换到托管模式且没有任何规则时，
// 自动补 80/443 放行，避免用户一应用就把站点关掉。
func (s *Service) SaveFirewallPolicy(hostID uint, req firewall.Policy) (*FirewallConfig, error) {
	pol := firewall.NormalizePolicy(req)
	if err := firewall.ValidatePolicy(pol); err != nil {
		return nil, err
	}
	cur, err := s.ensureFirewallPolicy(hostID)
	if err != nil {
		return nil, err
	}
	prevMode := cur.Mode
	err = s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Updates(map[string]any{
		"mode": pol.Mode, "default_input": pol.DefaultInput,
		"deadman_seconds": pol.DeadmanSeconds, "dirty": true,
	}).Error
	if err != nil {
		return nil, err
	}
	if pol.Mode == firewall.ModeManaged && prevMode != firewall.ModeManaged {
		var count int64
		s.db.Model(&model.HostFirewallRule{}).Where("host_id = ?", hostID).Count(&count)
		if count == 0 {
			seeds := []model.HostFirewallRule{
				{PortLo: 80, PortHi: 80, Note: "默认放行 HTTP"},
				{PortLo: 443, PortHi: 443, Note: "默认放行 HTTPS"},
				{PortLo: 443, PortHi: 443, Proto: "udp", Note: "默认放行 HTTP/3"},
			}
			for i := range seeds {
				seeds[i].HostID = hostID
				seeds[i].Direction = firewall.DirInput
				seeds[i].Action = firewall.ActionAccept
				if seeds[i].Proto == "" {
					seeds[i].Proto = "tcp"
				}
				seeds[i].Enabled = true
				seeds[i].SortOrder = (i + 1) * 10
				_ = s.db.Create(&seeds[i]).Error
			}
		}
	}
	return s.GetFirewallConfig(hostID)
}

func (s *Service) ruleMode(hostID uint) (string, error) {
	pol, err := s.ensureFirewallPolicy(hostID)
	if err != nil {
		return "", err
	}
	return pol.Mode, nil
}

// firewallInternalAllowSince 是「内网天然放行」开始生效的 Agent 版本。
// 更老的 Agent 没有这段无条件 accept，且会静默忽略新策略，必须拦住应用，
// 否则会出现「面板说内网放行、实际仍被封」的假象。
const firewallInternalAllowSince = "1.0.64"

func (s *Service) checkFirewallAgentVersion(hostID uint) error {
	// 面板自身是开发版/更旧版本时不做闸门，避免本地开发被自己拦住。
	if versionNewer(firewallInternalAllowSince, buildinfo.Version) {
		return nil
	}
	var h model.SshHost
	if err := s.db.Select("agent_version").First(&h, hostID).Error; err != nil {
		return nil
	}
	ver := strings.TrimSpace(h.AgentVersion)
	if ver == "" || ver == "内置" {
		return nil
	}
	if versionNewer(firewallInternalAllowSince, ver) {
		return fmt.Errorf("Agent 版本 %s 过旧：内网天然放行与云防火墙预设需要 v%s 及以上。请先在主机概览升级 Agent，再应用规则", ver, firewallInternalAllowSince)
	}
	return nil
}

// ApplyCloudPreset 一键切换为云防火墙语义：托管 + 公网默认拒绝 + 内网来源放行，
// 并补齐 80/443 放行；22 与面板端口由 Agent 不可变规则始终放行。
func (s *Service) ApplyCloudPreset(hostID uint) (*FirewallConfig, error) {
	if _, err := s.ensureFirewallPolicy(hostID); err != nil {
		return nil, err
	}
	if err := s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Updates(map[string]any{
		"mode": firewall.ModeManaged, "default_input": firewall.ActionDrop, "dirty": true,
	}).Error; err != nil {
		return nil, err
	}
	seeds := []struct {
		proto string
		port  int
		note  string
	}{
		{"tcp", 80, "云防火墙默认放行 HTTP"},
		{"tcp", 443, "云防火墙默认放行 HTTPS"},
		{"udp", 443, "云防火墙默认放行 HTTP/3"},
	}
	var maxOrder int
	s.db.Model(&model.HostFirewallRule{}).Where("host_id = ?", hostID).
		Select("COALESCE(MAX(sort_order), 0)").Scan(&maxOrder)
	for _, seed := range seeds {
		var count int64
		s.db.Model(&model.HostFirewallRule{}).Where(
			"host_id = ? AND action = ? AND proto = ? AND port_lo = ? AND port_hi = ? AND enabled = ?",
			hostID, firewall.ActionAccept, seed.proto, seed.port, seed.port, true,
		).Count(&count)
		if count > 0 {
			continue
		}
		maxOrder += 10
		if err := s.db.Create(&model.HostFirewallRule{
			HostID: hostID, Direction: firewall.DirInput, Action: firewall.ActionAccept,
			Proto: seed.proto, PortLo: seed.port, PortHi: seed.port, Note: seed.note,
			Enabled: true, SortOrder: maxOrder,
		}).Error; err != nil {
			return nil, err
		}
	}
	return s.GetFirewallConfig(hostID)
}

// CreateFirewallRule 新增规则；overlay 模式只允许 drop。
func (s *Service) CreateFirewallRule(hostID uint, in firewall.Rule) (*model.HostFirewallRule, error) {
	mode, err := s.ruleMode(hostID)
	if err != nil {
		return nil, err
	}
	in = firewall.NormalizeRule(in)
	if err := firewall.ValidateRule(in, mode); err != nil {
		return nil, err
	}
	var maxOrder int
	s.db.Model(&model.HostFirewallRule{}).Where("host_id = ?", hostID).Select("COALESCE(MAX(sort_order), 0)").Scan(&maxOrder)
	row := model.HostFirewallRule{
		HostID: hostID, Direction: in.Direction, Action: in.Action, Proto: in.Proto,
		PortLo: in.PortLo, PortHi: in.PortHi, Source: in.Source, Note: in.Note,
		Enabled: in.Enabled, SortOrder: maxOrder + 10,
	}
	if err := s.db.Create(&row).Error; err != nil {
		return nil, err
	}
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", true)
	return &row, nil
}

// UpdateFirewallRule 全量更新一条规则。
func (s *Service) UpdateFirewallRule(hostID, ruleID uint, in firewall.Rule) (*model.HostFirewallRule, error) {
	mode, err := s.ruleMode(hostID)
	if err != nil {
		return nil, err
	}
	in = firewall.NormalizeRule(in)
	if err := firewall.ValidateRule(in, mode); err != nil {
		return nil, err
	}
	var row model.HostFirewallRule
	if err := s.db.First(&row, "id = ? AND host_id = ?", ruleID, hostID).Error; err != nil {
		return nil, fmt.Errorf("规则不存在")
	}
	err = s.db.Model(&row).Updates(map[string]any{
		"direction": in.Direction, "action": in.Action, "proto": in.Proto,
		"port_lo": in.PortLo, "port_hi": in.PortHi, "source": in.Source,
		"note": in.Note, "enabled": in.Enabled,
	}).Error
	if err != nil {
		return nil, err
	}
	row.Direction, row.Action, row.Proto = in.Direction, in.Action, in.Proto
	row.PortLo, row.PortHi, row.Source = in.PortLo, in.PortHi, in.Source
	row.Note, row.Enabled = in.Note, in.Enabled
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", true)
	return &row, nil
}

// DeleteFirewallRule 删除一条规则。
func (s *Service) DeleteFirewallRule(hostID, ruleID uint) error {
	res := s.db.Where("id = ? AND host_id = ?", ruleID, hostID).Delete(&model.HostFirewallRule{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("规则不存在")
	}
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", true)
	return nil
}

// ApplyFirewall 把当前配置整包下发给 Agent；成功后 revision 进入 pending。
func (s *Service) ApplyFirewall(hostID uint, allowConflict bool) (map[string]any, error) {
	if !s.Online(hostID) {
		return nil, fmt.Errorf("Agent 离线，无法应用防火墙规则")
	}
	if err := s.checkFirewallAgentVersion(hostID); err != nil {
		return nil, err
	}
	cfg, err := s.GetFirewallConfig(hostID)
	if err != nil {
		return nil, err
	}
	pol := firewall.NormalizePolicy(firewall.Policy{
		Mode: cfg.Policy.Mode, DefaultInput: cfg.Policy.DefaultInput,
		DeadmanSeconds: cfg.Policy.DeadmanSeconds,
	})
	if err := firewall.ValidatePolicy(pol); err != nil {
		return nil, err
	}
	rules := make([]firewall.Rule, 0, len(cfg.Rules))
	for _, r := range cfg.Rules {
		fr := firewall.NormalizeRule(firewall.Rule{
			ID: r.ID, Direction: r.Direction, Action: r.Action, Proto: r.Proto,
			PortLo: r.PortLo, PortHi: r.PortHi, Source: r.Source, Note: r.Note,
			Enabled: r.Enabled, Order: r.SortOrder,
		})
		if err := firewall.ValidateRule(fr, pol.Mode); err != nil {
			return nil, fmt.Errorf("规则「%s」不合法: %w", ruleLabel(r), err)
		}
		rules = append(rules, fr)
	}

	revision := time.Now().UnixMilli()
	polJSON, _ := json.Marshal(pol)
	rulesJSON, _ := json.Marshal(rules)
	rev := model.HostFirewallRevision{
		HostID: hostID, Revision: revision, PolicyJSON: string(polJSON), RulesJSON: string(rulesJSON),
		Status: "applying", CreatedAt: time.Now(),
	}
	if err := s.db.Create(&rev).Error; err != nil {
		return nil, err
	}

	res, err := s.Exec(hostID, "firewall_apply", map[string]any{
		"revision": revision, "policy": pol, "rules": rules,
		"panelPort": s.cfg.Port, "allowConflict": allowConflict,
	}, 60*time.Second)
	if err != nil {
		s.db.Model(&rev).Updates(map[string]any{"status": "failed", "error": err.Error()})
		return nil, err
	}
	if !res.OK {
		s.db.Model(&rev).Updates(map[string]any{"status": "failed", "error": res.Output})
		return nil, fmt.Errorf("%s", res.Output)
	}
	now := time.Now()
	status := parseAgentStatus(res.Output)
	hash := managedString(status, "hash")
	s.db.Model(&rev).Updates(map[string]any{
		"status": "pending", "hash": hash, "applied_at": &now, "error": "",
	})
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", false)
	return map[string]any{"revision": revision, "agent": status}, nil
}

// ConfirmFirewall 确认当前 pending 版本，取消 deadman 回滚。
func (s *Service) ConfirmFirewall(hostID uint, revision int64) (map[string]any, error) {
	if !s.Online(hostID) {
		return nil, fmt.Errorf("Agent 离线，无法确认")
	}
	res, err := s.Exec(hostID, "firewall_confirm", map[string]any{"revision": revision}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, fmt.Errorf("%s", res.Output)
	}
	now := time.Now()
	q := s.db.Model(&model.HostFirewallRevision{}).Where("host_id = ?", hostID)
	if revision > 0 {
		q = q.Where("revision = ?", revision)
	} else {
		q = q.Where("status = ?", "pending")
	}
	q.Updates(map[string]any{"status": "confirmed", "confirmed_at": &now, "error": ""})
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", false)
	return parseAgentStatus(res.Output), nil
}

// RollbackFirewall 立即回滚到应用前现场。
func (s *Service) RollbackFirewall(hostID uint) (map[string]any, error) {
	if !s.Online(hostID) {
		return nil, fmt.Errorf("Agent 离线，无法回滚")
	}
	res, err := s.Exec(hostID, "firewall_rollback", nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, fmt.Errorf("%s", res.Output)
	}
	status := parseAgentStatus(res.Output)
	s.db.Model(&model.HostFirewallRevision{}).Where("host_id = ? AND status IN ?", hostID, []string{"pending", "applying"}).
		Updates(map[string]any{"status": "rolled_back", "error": "手动回滚"})
	// DB 仍是未生效的期望配置，重新标记为待应用。
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", true)
	return status, nil
}

// TakeoverFirewall 停用 ufw/firewalld，为托管模式清场。
func (s *Service) TakeoverFirewall(hostID uint, force bool) (string, *FirewallState, error) {
	if !s.Online(hostID) {
		return "", nil, fmt.Errorf("Agent 离线，无法接管")
	}
	res, err := s.Exec(hostID, "firewall_takeover", map[string]any{"force": force}, 60*time.Second)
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

// PanicFirewall 应急清空独立表并停用托管（面板再次应用可恢复）。
func (s *Service) PanicFirewall(hostID uint) (string, error) {
	if !s.Online(hostID) {
		return "", fmt.Errorf("Agent 离线，无法执行")
	}
	res, err := s.Exec(hostID, "firewall_panic", nil, 30*time.Second)
	if err != nil {
		return "", err
	}
	if !res.OK {
		return res.Output, fmt.Errorf("%s", res.Output)
	}
	s.db.Model(&model.HostFirewallRevision{}).Where("host_id = ? AND status = ?", hostID, "pending").
		Updates(map[string]any{"status": "rolled_back", "error": "panic 停用"})
	s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", true)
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

// FirewallState 合并 DB 期望与 Agent 实际状态；离线时仍返回配置供页面编辑。
func (s *Service) FirewallState(hostID uint) (*FirewallState, error) {
	cfg, err := s.GetFirewallConfig(hostID)
	if err != nil {
		return nil, err
	}
	out := &FirewallState{Online: s.Online(hostID), Policy: cfg.Policy, Rules: cfg.Rules, Agent: map[string]any{}}
	// 版本用于前端提示：旧 Agent 不认识「内网天然放行」，应用会被后端闸门拦住。
	var host model.SshHost
	agentVer := ""
	if err := s.db.Select("agent_version").First(&host, hostID).Error; err == nil {
		agentVer = host.AgentVersion
	}
	if !out.Online {
		out.Agent["managed"] = map[string]any{"status": "unknown"}
		out.Agent["backend"] = "none"
		out.Agent["active"] = false
		withAgentMeta(out.Agent, agentVer)
		return out, nil
	}
	res, err := s.Exec(hostID, "firewall_status", nil, 30*time.Second)
	if err != nil {
		out.Agent["statusError"] = err.Error()
		withAgentMeta(out.Agent, agentVer)
		return out, nil
	}
	if !res.OK {
		out.Agent["statusError"] = res.Output
		withAgentMeta(out.Agent, agentVer)
		return out, nil
	}
	out.Agent = parseAgentStatus(res.Output)
	withAgentMeta(out.Agent, agentVer)
	s.syncFirewallRevision(hostID, out.Agent)
	return out, nil
}

// withAgentMeta 把 Agent 版本与面板版本一并返回，前端据此提示升级（旧 Agent
// 不认识「内网天然放行」，应用会被后端闸门拦住）。
func withAgentMeta(m map[string]any, ver string) {
	m["version"] = ver
	m["panelVersion"] = buildinfo.Version
	m["minVersion"] = firewallInternalAllowSince
	m["outdated"] = ver != "" && ver != "内置" && versionNewer(firewallInternalAllowSince, ver)
}

// syncFirewallRevision 把 Agent 侧的 pending/confirmed/rolled_back 同步回面板历史，
// 包括 deadman 自动回滚这种没有 HTTP 请求触发的状态变化。
func (s *Service) syncFirewallRevision(hostID uint, status map[string]any) {
	managed, _ := status["managed"].(map[string]any)
	if managed == nil {
		return
	}
	rev := int64(numOf(managed["revision"]))
	st := str(managed["status"])
	if rev == 0 || st == "" || st == "none" || st == "unknown" {
		return
	}
	var row model.HostFirewallRevision
	if err := s.db.First(&row, "host_id = ? AND revision = ?", hostID, rev).Error; err != nil {
		return
	}
	now := time.Now()
	switch st {
	case "pending":
		if row.Status != "pending" {
			s.db.Model(&row).Update("status", "pending")
		}
	case "confirmed":
		if row.Status != "confirmed" {
			s.db.Model(&row).Updates(map[string]any{"status": "confirmed", "confirmed_at": &now, "error": ""})
		}
	case "rolled_back", "failed", "disabled":
		if row.Status != st {
			s.db.Model(&row).Updates(map[string]any{"status": st, "error": str(managed["lastError"])})
			s.db.Model(&model.HostFirewallPolicy{}).Where("host_id = ?", hostID).Update("dirty", true)
		}
	}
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

func ruleLabel(r model.HostFirewallRule) string {
	label := r.Note
	if label == "" {
		if r.PortLo > 0 {
			label = fmt.Sprintf("%s/%d", r.Proto, r.PortLo)
		} else {
			label = r.Source
		}
	}
	if label == "" {
		label = fmt.Sprintf("rule-%d", r.ID)
	}
	return label
}
