package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/firewall/runner"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

func newFirewallRouteServer(t *testing.T) (*Server, uint) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(
		&model.SshHost{}, &model.AuditLog{},
		&model.HostFirewallPolicy{}, &model.HostFirewallRule{}, &model.HostFirewallRevision{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	host := model.SshHost{Name: "test", Host: "203.0.113.10", Port: 22, Username: "root"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatalf("create host: %v", err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s := &Server{db: db, r: r, Agent: agent.New(&pkg.Config{Port: 9000, DataDir: t.TempDir()}, db, nil, ws.NewHub(), bus.New())}
	s.registerHostFirewallRoutes(r.Group("/api/hosts"))
	return s, host.ID
}

func doJSON(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.r.ServeHTTP(w, req)
	return w
}

// errCodeOf 断言错误响应体可解析，并返回稳定的语义错误码（不依赖界面语言文案）。
func errCodeOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析错误响应失败: %v body=%s", err, w.Body.String())
	}
	code, _ := body["code"].(string)
	return code
}

func TestHostFirewallConfigAndState(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	base := "/api/hosts/" + itoa(hostID) + "/firewall"

	cfgResp := doJSON(t, s, http.MethodGet, base+"/config", "")
	if cfgResp.Code != http.StatusOK {
		t.Fatalf("config code=%d body=%s", cfgResp.Code, cfgResp.Body.String())
	}
	var cfg map[string]any
	if err := json.Unmarshal(cfgResp.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	pol, _ := cfg["policy"].(map[string]any)
	if pol["enabled"] != false || pol["confirmTimeoutSec"] != float64(180) {
		t.Fatalf("默认策略应为关闭 / 180s: %v", pol)
	}
	rules, _ := cfg["rules"].([]any)
	if len(rules) != 0 {
		t.Fatalf("默认应无规则，实际 %d", len(rules))
	}

	// 离线也返回配置，页面可编辑。
	w := doJSON(t, s, http.MethodGet, base+"/state", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state code=%d body=%s", w.Code, w.Body.String())
	}
	var st map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st["online"] != false || st["local"] != false {
		t.Fatalf("离线远程主机 online/local 应为 false: %v", st)
	}
	pol, _ = st["policy"].(map[string]any)
	if pol["enabled"] != false {
		t.Fatalf("默认总开关应为关闭: %v", pol)
	}
	ag, _ := st["agent"].(map[string]any)
	managed, _ := ag["managed"].(map[string]any)
	if managed["status"] != "unknown" {
		t.Fatalf("离线主机执行器状态应为 unknown: %v", ag)
	}
}

func TestHostFirewallApplyGuard(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	base := "/api/hosts/" + itoa(hostID) + "/firewall"

	// Agent 离线时应用必须被拦住，不能产生“已应用”的假象。
	w := doJSON(t, s, http.MethodPost, base+"/apply", `{"enabled":true,"rules":[{"protocol":"tcp","portSpec":"80","enabled":true}]}`)
	if w.Code != http.StatusBadRequest || errCodeOf(t, w) != "network.firewall_apply_failed" {
		t.Fatalf("离线 apply 应 400，code=%d body=%s", w.Code, w.Body.String())
	}
	w = doJSON(t, s, http.MethodPost, base+"/confirm", `{"revision":1}`)
	if w.Code != http.StatusBadRequest || errCodeOf(t, w) != "network.firewall_confirm_failed" {
		t.Fatalf("离线 confirm 应 400，code=%d body=%s", w.Code, w.Body.String())
	}
	w = doJSON(t, s, http.MethodPost, base+"/rollback", "")
	if w.Code != http.StatusBadRequest || errCodeOf(t, w) != "network.firewall_rollback_failed" {
		t.Fatalf("离线 rollback 应 400，code=%d body=%s", w.Code, w.Body.String())
	}
	w = doJSON(t, s, http.MethodPost, base+"/apply", `not-json`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400，code=%d", w.Code)
	}

	w = doJSON(t, s, http.MethodGet, base+"/revisions", "")
	if w.Code != http.StatusOK {
		t.Fatalf("revisions code=%d body=%s", w.Code, w.Body.String())
	}
	if strings.TrimSpace(w.Body.String()) == "null" {
		t.Fatal("revisions 应返回空数组而不是 null")
	}
}

func TestHostFirewallLocalHostAccepted(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("local", true)
	base := "/api/hosts/" + itoa(hostID) + "/firewall"

	w := doJSON(t, s, http.MethodGet, base+"/state", "")
	if w.Code != http.StatusOK {
		t.Fatalf("内置主机不再拒绝，应 200；code=%d body=%s", w.Code, w.Body.String())
	}
	var st map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st["local"] != true || st["online"] != true {
		t.Fatalf("本机应 local=true online=true: %v", st)
	}
	if runner.Available() != nil {
		// 无 nft 的测试环境应暴露能力缺失，供前端禁用开关。
		ag, _ := st["agent"].(map[string]any)
		if ag["nftAvailable"] != false {
			t.Fatalf("缺少 nft 时 nftAvailable 应为 false: %v", ag)
		}
	}

	if runner.Available() == nil {
		t.Skip("当前测试环境有 nft，跳过缺失预检用例")
	}
	w = doJSON(t, s, http.MethodPost, base+"/apply", `{"enabled":true}`)
	if w.Code != http.StatusBadRequest || errCodeOf(t, w) != "network.firewall_apply_failed" {
		t.Fatalf("本机缺少 nft 时 apply 应 400 预检错误，code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHostFirewallProxyPorts(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	if err := s.db.AutoMigrate(&model.Site{}); err != nil {
		t.Fatal(err)
	}
	site := model.Site{Domain: "app.example.com", Type: "proxy", Upstream: "http://127.0.0.1:3000"}
	if err := s.db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s, http.MethodGet, "/api/hosts/"+itoa(hostID)+"/firewall/proxy-ports", "")
	if w.Code != http.StatusOK {
		t.Fatalf("proxy-ports code=%d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		ProxiedPorts []int `json:"proxiedPorts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.ProxiedPorts) != 1 || out.ProxiedPorts[0] != 3000 {
		t.Fatalf("应返回反代端口 3000，实际 %v", out.ProxiedPorts)
	}
}

// 确保 agent.New 的 cfg 不为 nil：本机 runner 的状态文件要落在临时数据目录。
func itoa(v uint) string {
	return strconv.FormatUint(uint64(v), 10)
}
