package agent

import (
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

func newFirewallTestService(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(
		&model.SshHost{}, &model.HostFirewallPolicy{}, &model.HostFirewallRule{}, &model.HostFirewallRevision{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &Service{db: db, cfg: &pkg.Config{Port: 9000}}, db
}

func TestFirewallConfigDefaultsAndSeed(t *testing.T) {
	s, _ := newFirewallTestService(t)
	cfg, err := s.GetFirewallConfig(7)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.Mode != firewall.ModeOverlay || cfg.Policy.DefaultInput != firewall.ActionAccept {
		t.Fatalf("默认应为叠加/放行: %+v", cfg.Policy)
	}

	// 切到托管模式应自动补 80/443 放行，避免一应用就关掉站点。
	cfg, err = s.SaveFirewallPolicy(7, firewall.Policy{
		Mode: firewall.ModeManaged, DefaultInput: firewall.ActionDrop, DeadmanSeconds: 120,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.Mode != firewall.ModeManaged || cfg.Policy.DeadmanSeconds != 120 {
		t.Fatalf("策略未保存: %+v", cfg.Policy)
	}
	if len(cfg.Rules) != 3 {
		t.Fatalf("托管模式应补 3 条默认放行，实际 %d", len(cfg.Rules))
	}
	for _, r := range cfg.Rules {
		if r.Action != firewall.ActionAccept || !r.Enabled {
			t.Fatalf("默认规则应为启用的放行: %+v", r)
		}
	}
}

func TestFirewallRuleValidationByMode(t *testing.T) {
	s, _ := newFirewallTestService(t)
	if _, err := s.CreateFirewallRule(1, firewall.Rule{
		Direction: "input", Action: "accept", Proto: "tcp", PortLo: 8080, Enabled: true,
	}); err == nil {
		t.Fatal("叠加模式不应允许放行规则")
	}
	if _, err := s.SaveFirewallPolicy(1, firewall.Policy{Mode: firewall.ModeManaged, DefaultInput: firewall.ActionDrop, DeadmanSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	row, err := s.CreateFirewallRule(1, firewall.Rule{
		Direction: "input", Action: "accept", Proto: "tcp", PortLo: 8080, Enabled: true, Note: "应用端口",
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.SortOrder == 0 {
		t.Fatal("排序值应自动分配")
	}
	if _, err := s.UpdateFirewallRule(1, row.ID, firewall.Rule{
		Direction: "forward", Action: "accept", Proto: "tcp", PortLo: 8080, Enabled: true,
	}); err == nil {
		t.Fatal("转发链不应允许放行规则")
	}
	if err := s.DeleteFirewallRule(1, row.ID); err != nil {
		t.Fatal(err)
	}
	cfg, _ := s.GetFirewallConfig(1)
	if cfg.Policy.Dirty != true {
		t.Fatal("增删规则后应标记待应用")
	}
}

func TestFirewallApplyRequiresOnlineAgent(t *testing.T) {
	s, _ := newFirewallTestService(t)
	if _, err := s.ApplyFirewall(9, false); err == nil {
		t.Fatal("Agent 离线时应用应失败")
	}
}

func TestCloudPreset(t *testing.T) {
	s, _ := newFirewallTestService(t)
	// 已有封禁规则应保留，预设只补放行。
	if _, err := s.CreateFirewallRule(3, firewall.Rule{
		Direction: "input", Action: "drop", Proto: "tcp", PortLo: 3306, Enabled: true, Note: "关闭数据库公网",
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.ApplyCloudPreset(3)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.Mode != firewall.ModeManaged || cfg.Policy.DefaultInput != firewall.ActionDrop {
		t.Fatalf("云预设策略不正确: %+v", cfg.Policy)
	}
	if len(cfg.Rules) != 4 {
		t.Fatalf("应保留 3306 封禁并补 3 条放行，实际 %d 条", len(cfg.Rules))
	}
	allowed := map[int]bool{}
	keptDeny := false
	for _, r := range cfg.Rules {
		if r.Action == firewall.ActionDrop && r.PortLo == 3306 {
			keptDeny = true
		}
		if r.Action == firewall.ActionAccept {
			allowed[r.PortLo] = true
		}
	}
	if !keptDeny {
		t.Fatal("预设不应删除已有封禁规则")
	}
	for _, p := range []int{80, 443} {
		if !allowed[p] {
			t.Fatalf("云预设应放行 %d/tcp", p)
		}
	}
	// 幂等：重复执行不应重复插入。
	cfg2, err := s.ApplyCloudPreset(3)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg2.Rules) != 4 {
		t.Fatalf("重复应用云预设不应新增规则，实际 %d 条", len(cfg2.Rules))
	}
}

func TestFirewallAgentVersionGate(t *testing.T) {
	old := buildinfo.Version
	buildinfo.Version = "1.0.64"
	t.Cleanup(func() { buildinfo.Version = old })

	s, db := newFirewallTestService(t)
	host := model.SshHost{Name: "old", Host: "203.0.113.9", Port: 22, Username: "root", AgentVersion: "1.0.62"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.checkFirewallAgentVersion(host.ID); err == nil || !strings.Contains(err.Error(), "过旧") {
		t.Fatalf("旧 Agent 应被拦住，err=%v", err)
	}
	db.Model(&host).Update("agent_version", "1.0.64")
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("同版本不应拦住: %v", err)
	}
	db.Model(&host).Update("agent_version", "v1.0.65")
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("新版本不应拦住: %v", err)
	}
	db.Model(&host).Update("agent_version", "内置")
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("内置主机应跳过: %v", err)
	}
}
