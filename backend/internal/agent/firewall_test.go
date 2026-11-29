package agent

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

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
	if err := db.AutoMigrate(&model.HostFirewallPolicy{}, &model.HostFirewallRule{}, &model.HostFirewallRevision{}); err != nil {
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
	cfg, err = s.SaveFirewallPolicy(7, firewall.Policy{Mode: firewall.ModeManaged, DefaultInput: firewall.ActionDrop, DeadmanSeconds: 120})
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
