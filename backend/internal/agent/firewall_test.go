package agent

import (
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/firewall/runner"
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
		&model.SshHost{}, &model.Site{}, &model.HostFirewallPolicy{}, &model.HostFirewallRule{}, &model.HostFirewallRevision{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &Service{db: db, cfg: &pkg.Config{Port: 9000, DataDir: t.TempDir()}}, db
}

func TestFirewallConfigDefaults(t *testing.T) {
	s, _ := newFirewallTestService(t)
	cfg, err := s.GetFirewallConfig(7)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.Enabled {
		t.Fatalf("默认应关闭总开关: %+v", cfg.Policy)
	}
	if cfg.Policy.ConfirmTimeoutSec != firewall.DefaultConfirmTimeout {
		t.Fatalf("默认确认超时应为 %d，实际 %d", firewall.DefaultConfirmTimeout, cfg.Policy.ConfirmTimeoutSec)
	}
	if cfg.Policy.Status != firewall.StatusDisabled {
		t.Fatalf("默认状态应为 disabled，实际 %q", cfg.Policy.Status)
	}
	if len(cfg.Rules) != 0 {
		t.Fatalf("默认不应有规则，实际 %d", len(cfg.Rules))
	}
}

func TestFirewallApplyLocalRequiresNft(t *testing.T) {
	if runner.Available() == nil {
		t.Skip("当前测试环境有 nft，跳过缺失预检用例")
	}
	s, db := newFirewallTestService(t)
	host := model.SshHost{Name: "本机", Host: "127.0.0.1", Local: true}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	_, err := s.ApplyFirewall(host.ID, FirewallApplyRequest{Enabled: true})
	if err == nil || !strings.Contains(err.Error(), "本机防火墙不可用") {
		t.Fatalf("本机缺少 nft 时应给出明确预检错误，实际 %v", err)
	}
}

func TestFirewallApplyRemoteOffline(t *testing.T) {
	s, db := newFirewallTestService(t)
	host := model.SshHost{Name: "远程", Host: "203.0.113.9", Local: false}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyFirewall(host.ID, FirewallApplyRequest{Enabled: true}); err == nil || !strings.Contains(err.Error(), "离线") {
		t.Fatalf("Agent 离线时应用应失败，实际 %v", err)
	}
	if _, err := s.ConfirmFirewall(host.ID, 1); err == nil || !strings.Contains(err.Error(), "离线") {
		t.Fatalf("Agent 离线时确认应失败，实际 %v", err)
	}
}

func TestFirewallAgentVersionGate(t *testing.T) {
	old := buildinfo.Version
	buildinfo.Version = "1.0.66"
	t.Cleanup(func() { buildinfo.Version = old })

	s, db := newFirewallTestService(t)
	host := model.SshHost{Name: "old", Host: "203.0.113.9", Port: 22, Username: "root", AgentVersion: "1.0.62"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.checkFirewallAgentVersion(host.ID); err == nil || !strings.Contains(err.Error(), "过旧") {
		t.Fatalf("旧 Agent 应被拦住，err=%v", err)
	}
	db.Model(&host).Update("agent_version", "1.0.66")
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("同版本不应拦住: %v", err)
	}
	db.Model(&host).Update("agent_version", "v1.0.67")
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("新版本不应拦住: %v", err)
	}
	db.Model(&host).Update("agent_version", "内置")
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("内置主机应跳过: %v", err)
	}

	buildinfo.Version = "1.0.64"
	if err := s.checkFirewallAgentVersion(host.ID); err == nil || !strings.Contains(err.Error(), "面板版本") {
		t.Fatalf("面板低于最低版本应拒绝应用，err=%v", err)
	}
	buildinfo.Version = "dev"
	if err := s.checkFirewallAgentVersion(host.ID); err != nil {
		t.Fatalf("开发版应跳过闸门: %v", err)
	}
}

func TestProxiedPortsFromSites(t *testing.T) {
	s, db := newFirewallTestService(t)
	sites := []model.Site{
		{Domain: "a.example.com", Type: "proxy", Upstream: "http://127.0.0.1:3000"},
		{Domain: "b.example.com", Type: "proxy", Upstream: "127.0.0.1:3000"},
		{Domain: "c.example.com", Type: "proxy", Upstream: "http://127.0.0.1:8080/"},
		{Domain: "d.example.com", Type: "static", Upstream: "127.0.0.1:9999"},
		{Domain: "e.example.com", Type: "proxy", Upstream: "unix:/run/app.sock"},
	}
	for i := range sites {
		if err := db.Create(&sites[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	ports := s.proxiedPorts()
	if len(ports) != 2 || ports[0] != 3000 || ports[1] != 8080 {
		t.Fatalf("应去重并排序得到 [3000 8080]，实际 %v", ports)
	}
}

func TestPortForwardAllowsShownOnFirewallState(t *testing.T) {
	s, db := newFirewallTestService(t)
	if err := db.AutoMigrate(&model.PortForward{}); err != nil {
		t.Fatal(err)
	}
	host := model.SshHost{Name: "h", Host: "203.0.113.9"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	rows := []model.PortForward{
		{HostID: host.ID, Enabled: true, ListenAddr: "0.0.0.0", ListenPort: 9900, Protocol: "tcp", TargetAddr: "127.0.0.1", TargetPort: 8080},
		{HostID: host.ID, Enabled: true, ListenAddr: "0.0.0.0", ListenPort: 8443, Protocol: "tcp", SourceCIDRs: "203.0.113.0/24"},
		{HostID: host.ID, Enabled: false, ListenAddr: "0.0.0.0", ListenPort: 7000, Protocol: "tcp"},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	// GORM 对带 default:true 的 bool 零值会省略，直接 Create 会存成启用；
	// 这里显式改回停用，验证防火墙只列启用中的映射。
	if err := db.Model(&rows[2]).UpdateColumn("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	st, err := s.FirewallState(host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.PortForwardAllows) != 2 {
		t.Fatalf("只应列出启用中的端口转发，实际 %+v", st.PortForwardAllows)
	}
	byPort := map[int]PortForwardAllow{}
	for _, a := range st.PortForwardAllows {
		byPort[a.ListenPort] = a
	}
	if !byPort[9900].OpenToInternet {
		t.Fatal("通配监听且未限定来源应标记为公网可达")
	}
	if byPort[8443].OpenToInternet {
		t.Fatal("限定来源的映射不应标记为公网可达")
	}
	if len(byPort[8443].SourceCIDRs) != 1 || byPort[8443].SourceCIDRs[0] != "203.0.113.0/24" {
		t.Fatalf("来源列表应原样带出，实际 %v", byPort[8443].SourceCIDRs)
	}
}

func TestUpstreamPort(t *testing.T) {
	cases := map[string]int{
		"http://127.0.0.1:3000":  3000,
		"https://10.0.0.2:8443/": 8443,
		"127.0.0.1:8080":         8080,
		"unix:/run/app.sock":     0,
		"http://example.com":     0,
		"":                       0,
	}
	for in, want := range cases {
		if got := upstreamPort(in); got != want {
			t.Fatalf("upstreamPort(%q)=%d，期望 %d", in, got, want)
		}
	}
}

func TestSyncFirewallRevision(t *testing.T) {
	s, db := newFirewallTestService(t)
	if _, err := s.ensureFirewallPolicy(3); err != nil {
		t.Fatal(err)
	}
	row := model.HostFirewallRevision{HostID: 3, Revision: 4, Status: "pending"}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	s.syncFirewallRevision(3, map[string]any{
		"managed": map[string]any{"revision": float64(4), "status": firewall.StatusActive},
	})
	var pol model.HostFirewallPolicy
	if err := db.First(&pol, "host_id = ?", 3).Error; err != nil {
		t.Fatal(err)
	}
	if pol.Status != firewall.StatusActive || pol.AppliedRevision != 4 || pol.Dirty {
		t.Fatalf("active 应回写已确认版本并清除 dirty: %+v", pol)
	}
	var got model.HostFirewallRevision
	if err := db.First(&got, "host_id = ? AND revision = ?", 3, 4).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != "confirmed" {
		t.Fatalf("历史行应标记 confirmed，实际 %q", got.Status)
	}

	s.syncFirewallRevision(3, map[string]any{
		"managed": map[string]any{"revision": float64(4), "status": firewall.StatusRolledBack, "lastError": "超时"},
	})
	db.First(&pol, "host_id = ?", 3)
	if pol.Status != firewall.StatusRolledBack || !pol.Dirty {
		t.Fatalf("rolled_back 应标记 dirty 待重新应用: %+v", pol)
	}
}
