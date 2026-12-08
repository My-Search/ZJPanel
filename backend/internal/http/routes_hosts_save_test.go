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
	"zjpanel/backend/internal/mesh"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

// hostSaveServer 只装配 POST /api/hosts 需要的依赖（db + Agent + SecretBox + 已登录会话）。
type hostSaveServer struct {
	s    *Server
	db   *gorm.DB
	auth *middleware.Auth
}

func newHostSaveServer(t *testing.T) *hostSaveServer {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.SshHost{}, &model.AuditLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	box := pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	// 密码指纹固定返回，登录后会话始终有效，测试不必关心凭据。
	auth := middleware.NewAuth(func(uint) (string, bool) { return pkg.PwFingerprint("fp"), true })
	// 通过真实引擎走一次登录，确保 Set-Cookie 真的写进响应头。
	r.POST("/test-login", func(c *gin.Context) { auth.Login(c, 1, "admin", "fp") })
	s := &Server{
		db: db, r: r, box: box, auth: auth,
		Agent: agent.New(&pkg.Config{Port: 9000, DataDir: t.TempDir()}, db, box, ws.NewHub(), bus.New()),
		Mesh:  mesh.New(db, nil),
	}
	s.registerHostRoutes()
	return &hostSaveServer{s: s, db: db, auth: auth}
}

// do 发一个已登录请求：先登录拿 cookie，再带上它发实际请求。
func (h *hostSaveServer) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	loginRec := httptest.NewRecorder()
	h.s.r.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/test-login", nil))
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("登录未签发 cookie")
	}

	var rdr *strings.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rdr = strings.NewReader(string(raw))
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.s.r.ServeHTTP(w, req)
	return w
}

// 命令安装（无 SSH 地址）的主机改名不应被「host 必填」拦住，
// 且不能被顺手改写成半残的 password 主机。
func TestSaveHostRenameAgentOnly(t *testing.T) {
	h := newHostSaveServer(t)
	host := model.SshHost{Name: "旧名字", AuthType: "none", AgentStatus: "online", Hostname: "DESKTOP-X"}
	if err := h.db.Create(&host).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	w := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": host.ID, "name": "新名字", "group": "生产", "host": "",
		"port": 0, "username": "", "authType": "none",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("改名应成功，实际 %d: %s", w.Code, w.Body.String())
	}
	var got model.SshHost
	if err := h.db.First(&got, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Name != "新名字" || got.Group != "生产" {
		t.Errorf("元信息未保存: name=%q group=%q", got.Name, got.Group)
	}
	if got.Host != "" {
		t.Errorf("host 应保持为空，实际 %q", got.Host)
	}
	if got.AuthType != "none" {
		t.Errorf("authType 应保持 none（不能被改成 password），实际 %q", got.AuthType)
	}
}

// 新建 SSH 主机仍然必须填 host。
func TestSaveHostCreateRequiresHost(t *testing.T) {
	h := newHostSaveServer(t)
	w := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"name": "新主机", "host": "", "port": 22, "username": "root", "authType": "password",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("新建空 host 应 400，实际 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "host 必填") {
		t.Errorf("错误信息应说明 host 必填，实际 %s", w.Body.String())
	}
}

// 给仅 Agent 的主机补 SSH 地址应走正常分支并落库。
func TestSaveHostAttachSSHToAgentOnly(t *testing.T) {
	h := newHostSaveServer(t)
	host := model.SshHost{Name: "agent-only", AuthType: "none", AgentStatus: "online"}
	if err := h.db.Create(&host).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	w := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": host.ID, "name": "agent-only", "host": "10.0.0.9", "port": 22,
		"username": "root", "authType": "password", "password": "pw",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("补 SSH 地址应成功，实际 %d: %s", w.Code, w.Body.String())
	}
	var got model.SshHost
	if err := h.db.First(&got, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Host != "10.0.0.9" || got.AuthType != "password" || got.Username != "root" {
		t.Errorf("SSH 字段未落库: host=%q auth=%q user=%q", got.Host, got.AuthType, got.Username)
	}
}

// 离线主机的升级请求应立刻给出明确原因，而不是排队等到超时。
func TestUpgradeAgentOffline(t *testing.T) {
	h := newHostSaveServer(t)
	host := model.SshHost{Name: "offline", Host: "203.0.113.7", Port: 22, AuthType: "password", AgentStatus: "offline", OS: "linux"}
	if err := h.db.Create(&host).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	w := h.do(t, http.MethodPost, "/api/hosts/"+strconv.Itoa(int(host.ID))+"/agent/upgrade", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("离线升级应 400，实际 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "不在线") {
		t.Errorf("应说明 Agent 不在线，实际 %s", w.Body.String())
	}
}

// 新建主机默认加入虚拟组网：分配组网地址并把期望态置为开启，
// 这样 Agent 装上/回连后由 welcome 自动建隧道，用户不用再去点一次开关。
func TestSaveHostJoinsMeshByDefault(t *testing.T) {
	h := newHostSaveServer(t)
	w := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"name": "新主机", "host": "10.0.0.10", "port": 22,
		"username": "root", "authType": "password", "password": "pw",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("创建应成功，实际 %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID uint `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ID == 0 {
		t.Fatalf("解析响应失败: %v %s", err, w.Body.String())
	}
	var got model.SshHost
	if err := h.db.First(&got, resp.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !got.TunnelEnabled {
		t.Error("新主机应默认开启隧道（加入虚拟组网）")
	}
	if got.MeshIP == "" {
		t.Error("新主机应分配组网地址")
	}
	if got.TunnelStatus != "pending" {
		t.Errorf("状态应为 pending（等 Agent 建链），实际 %q", got.TunnelStatus)
	}
}
