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
	"zjpanel/backend/internal/model"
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
	s := &Server{db: db, r: r, Agent: agent.New(nil, db, nil, ws.NewHub(), bus.New())}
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

func TestHostFirewallRoutesConfigAndApplyGuard(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	base := "/api/hosts/" + itoa(hostID) + "/firewall"

	// 离线也返回配置，页面可编辑。
	w := doJSON(t, s, http.MethodGet, base+"/state", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state code=%d body=%s", w.Code, w.Body.String())
	}
	var st map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st["online"] != false {
		t.Fatalf("离线主机 online 应为 false: %v", st["online"])
	}
	pol, _ := st["policy"].(map[string]any)
	if pol["mode"] != "overlay" {
		t.Fatalf("默认模式应为 overlay: %v", pol)
	}

	// 切托管 + 默认拒绝，应自动补 80/443 放行。
	w = doJSON(t, s, http.MethodPut, base+"/policy", `{"mode":"managed","defaultInput":"drop","deadmanSeconds":120}`)
	if w.Code != http.StatusOK {
		t.Fatalf("policy code=%d body=%s", w.Code, w.Body.String())
	}
	var cfg map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &cfg)
	rules, _ := cfg["rules"].([]any)
	if len(rules) != 3 {
		t.Fatalf("托管模式应自动补 3 条默认放行，实际 %d", len(rules))
	}

	// 叠加模式禁止放行规则；托管模式下允许。
	w = doJSON(t, s, http.MethodPost, base+"/rules", `{"direction":"input","action":"drop","proto":"tcp","portLo":3306,"enabled":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("add drop code=%d body=%s", w.Code, w.Body.String())
	}

	// Agent 离线时应用必须被拦住，不能产生“已应用”的假象。
	w = doJSON(t, s, http.MethodPost, base+"/apply", `{}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "离线") {
		t.Fatalf("离线 apply 应 400，code=%d body=%s", w.Code, w.Body.String())
	}

	w = doJSON(t, s, http.MethodGet, base+"/revisions", "")
	if w.Code != http.StatusOK {
		t.Fatalf("revisions code=%d", w.Code)
	}
}

func TestHostFirewallRoutesRejectLocalHost(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("local", true)
	w := doJSON(t, s, http.MethodGet, "/api/hosts/"+itoa(hostID)+"/firewall/state", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("内置主机应 400，code=%d", w.Code)
	}
}

func TestHostFirewallCloudPreset(t *testing.T) {
	s, hostID := newFirewallRouteServer(t)
	base := "/api/hosts/" + itoa(hostID) + "/firewall"
	w := doJSON(t, s, http.MethodPost, base+"/preset/cloud", "")
	if w.Code != http.StatusOK {
		t.Fatalf("云预设 code=%d body=%s", w.Code, w.Body.String())
	}
	var cfg map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	pol, _ := cfg["policy"].(map[string]any)
	if pol["mode"] != "managed" || pol["defaultInput"] != "drop" || pol["allowPrivate"] != true {
		t.Fatalf("云预设策略不正确: %v", pol)
	}
	rules, _ := cfg["rules"].([]any)
	if len(rules) != 3 {
		t.Fatalf("云预设应自动开放 80/443（3 条），实际 %d", len(rules))
	}
}

func itoa(v uint) string {
	return strconv.FormatUint(uint64(v), 10)
}
