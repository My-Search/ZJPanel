package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/sitecheck"
)

type testSiteCheck struct {
	status string
	calls  int
}

func (c *testSiteCheck) TestFresh(_ model.Site, _ model.SiteCheckConfig) sitecheck.Result {
	c.calls++
	if c.status == sitecheck.StatusOnline {
		return sitecheck.Result{Status: c.status, Code: 200}
	}
	return sitecheck.Result{Status: c.status, Code: 503}
}

// 本地 WebSocket 模拟同机 Agent，不调用本机 nft。真实经过命令序列化、版本事务和确认核验。
func TestFirewallChangeAndRestore(t *testing.T) {
	version := buildinfo.Version
	buildinfo.Version = "1.20.1"
	t.Cleanup(func() { buildinfo.Version = version })
	s, db := newFirewallTestService(t)
	if err := db.AutoMigrate(&model.AgentCommand{}, &model.SiteCheckConfig{}); err != nil {
		t.Fatal(err)
	}
	host := model.SshHost{Host: "192.0.2.1", OS: "linux", OnPanelHost: true, AgentCaps: "firewall,firewall_v2,firewall_v3"}
	site := model.Site{Domain: "test.example"}
	for _, record := range []any{&host, &site} {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.SiteCheckConfig{SiteID: site.ID, Enabled: true, TargetURL: "https://test.example/health"}).Error; err != nil {
		t.Fatal(err)
	}
	check := &testSiteCheck{status: sitecheck.StatusOffline}
	s.SetFirewallSiteChecker(check)
	sites, err := s.FirewallSites()
	if err != nil || len(sites) != 1 || sites[0].ID != site.ID {
		t.Fatalf("站点列表异常: %+v %v", sites, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	requests := make(chan map[string]any, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			var msg struct {
				ID, Kind string
				Params   map[string]any
			}
			if wsjson.Read(ctx, c, &msg) != nil {
				return
			}
			p := msg.Params
			requests <- p
			m := map[string]any{"revision": p["revision"], "hash": "snapshot", "enabled": true, "protocolScoped": true, "status": "pending_confirm", "remainingSeconds": 120}
			m["protectedTcpPorts"] = []int{22, 9000}
			m["protectedKnown"] = true
			if msg.Kind == "fw.confirm" {
				m["status"] = "active"
				m["appliedRevision"] = p["revision"]
			}
			b, _ := json.Marshal(map[string]any{"managed": m, "drift": false, "nftAvailable": true})
			s.mu.Lock()
			ch := s.waiters[msg.ID]
			delete(s.waiters, msg.ID)
			s.mu.Unlock()
			ch <- result{OK: true, Output: string(b)}
		}
	}))
	defer server.Close()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	s.conns = map[uint]*conn{host.ID: {c: c}}
	s.waiters = map[string]chan result{}
	zero := int64(0)
	req := FirewallApplyRequest{Enabled: true, BaseRevision: &zero, Settings: &firewall.Settings{ManualConfirm: true, CheckSiteID: site.ID}, Rules: []firewall.Rule{{Proto: "tcp", PortSpec: "443", Enabled: true}}}
	out, err := s.ApplyFirewall(host.ID, req)
	if err != nil || out["manualRequired"] != true {
		t.Fatalf("手动确认未生效: %v %v", out, err)
	}
	if params := <-requests; params["localMode"] != true || params["panelPort"] != float64(9000) {
		t.Fatalf("同机 agent 没有面板保护: %+v", params)
	}
	if _, err := s.ConfirmFirewall(host.ID, 1); err == nil || err.Error() != "network.firewall_manual_required" {
		t.Fatalf("不允许自动确认: %v", err)
	}
	if _, err := s.ConfirmFirewallChange(host.ID, 1, true); err == nil || err.Error() != "network.firewall_check_failed" {
		t.Fatalf("应被业务核验阻止: %v", err)
	}
	v, err := s.FirewallVersion(host.ID, 1)
	if err != nil || v.Status != "pending" || v.CheckCode != 503 || len(requests) > 0 {
		t.Fatalf("核验失败不得撤销定时器: %+v %v", v, err)
	}
	check.status = sitecheck.StatusOnline
	if _, err := s.ConfirmFirewallChange(host.ID, 1, true); err != nil {
		t.Fatal(err)
	}
	if (<-requests)["hash"] != "snapshot" || check.calls != 2 {
		t.Fatal("重试必须重新核验站点和哈希")
	}
	if _, err := s.ApplyFirewall(host.ID, req); err == nil || err.Error() != "network.firewall_stale" {
		t.Fatalf("过期预览必须拒绝: %v", err)
	}
	one := int64(1)
	restore := FirewallApplyRequest{BaseRevision: &one, RestoreRevision: 1, Rules: []firewall.Rule{{PortSpec: "9999", Enabled: true}}}
	if _, err := s.ApplyFirewall(host.ID, restore); err != nil {
		t.Fatal(err)
	}
	<-requests
	restored, err := s.FirewallVersion(host.ID, 2)
	if err != nil || restored.RestoredFrom != 1 || len(restored.Rules) != 1 || restored.Rules[0].PortSpec != "443" || !restored.ManualRequired || restored.Policy.Settings.CheckSiteID != site.ID {
		t.Fatalf("恢复必须使用服务端快照并生成新版本: %+v %v", restored, err)
	}
	original, err := s.FirewallVersion(host.ID, 1)
	if err != nil || original.Status != "confirmed" || original.CheckCode != 200 {
		t.Fatal("不能覆盖原历史版本")
	}
	if _, err := s.FirewallVersion(host.ID+1, 1); err == nil {
		t.Fatal("版本必须属于本主机")
	}
}

func TestFirewallReapplyAfterRollbackNeedsReview(t *testing.T) {
	s, db := newFirewallTestService(t)
	row := model.HostFirewallRevision{HostID: 8, Revision: 1, Status: "confirmed", RulesJSON: `[]`,
		PolicyJSON: `{"enabled":true,"settings":{"ssh":{"mode":"internal"}}}`}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	cur := model.HostFirewallPolicy{HostID: 8, Revision: 2, AppliedRevision: 1, Enabled: true, Dirty: true, Status: firewall.StatusRolledBack}
	req := FirewallApplyRequest{Enabled: true, Settings: &firewall.Settings{}}
	if _, err := s.prepareFirewall(&cur, &req); err == nil || err.Error() != "network.firewall_management_ack" {
		t.Fatalf("重试已回滚的放宽策略必须再次核对: %v", err)
	}
	req.ManagementAck = true
	if manual, err := s.prepareFirewall(&cur, &req); err != nil || !manual {
		t.Fatalf("放宽管理入口必须手动确认: manual=%t err=%v", manual, err)
	}
	missing := FirewallApplyRequest{Enabled: true}
	if _, err := s.prepareFirewall(&cur, &missing); err == nil || err.Error() != "network.firewall_management_invalid" {
		t.Fatalf("缺少管理策略必须拒绝: %v", err)
	}
}

func TestFirewallManagementReport(t *testing.T) {
	policy := firewall.Policy{Enabled: true}
	status := map[string]any{"managed": map[string]any{"protectedKnown": true, "protectedTcpPorts": []any{float64(22), float64(9000)}}}
	if !managementApplied(status, policy, 9000) || managementApplied(status, policy, 9443) {
		t.Fatal("同机必须核对应用快照中的面板端口")
	}
	policy.Settings.SSH.Mode = "internal"
	if managementApplied(status, policy, 9000) {
		t.Fatal("旧回执不能确认自定义管理策略")
	}
	status["effective"] = map[string]any{"settings": policy.Settings, "panelPort": 9000}
	if !managementApplied(status, policy, 9000) || managementApplied(status, policy, 0) {
		t.Fatal("执行快照必须与管理策略和同机状态一致")
	}
}

func TestFirewallManagementRequiresAckAndCapability(t *testing.T) {
	s, db := newFirewallTestService(t)
	h := model.SshHost{OS: "linux", AgentCaps: "firewall,firewall_v2"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	s.conns = map[uint]*conn{h.ID: {}}
	r := FirewallApplyRequest{Enabled: true, Settings: &firewall.Settings{SSH: firewall.Access{Mode: "internal"}}}
	for _, code := range []string{"network.firewall_management_ack", "network.firewall_v3_required"} {
		if _, err := s.ApplyFirewall(h.ID, r); err == nil || err.Error() != code {
			t.Fatalf("应拒绝: %s got %v", code, err)
		}
		r.ManagementAck = true
	}
	cfg, err := s.GetFirewallConfig(h.ID)
	if err != nil || cfg.Policy.Revision != 0 {
		t.Fatal("拒绝时不应产生版本")
	}
	for _, target := range []string{"", "http://localhost:9000", "https://[::1]", "http://127.0.0.1", "ftp://test.example"} {
		if checkTarget(target) {
			t.Fatalf("不应作为站点核验目标: %s", target)
		}
	}
}
