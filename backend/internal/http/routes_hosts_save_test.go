package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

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
	// :memory: 每个连接都是独立库；WebSocket 测试的 handler 跑在别的 goroutine，
	// 必须限制成单连接，否则会拿到空库报 "no such table"。
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.SshHost{}, &model.AuditLog{}, &model.AgentBootstrap{}, &model.AgentCommand{}, &model.DefenseCheck{}, &model.DefenseEvent{}); err != nil {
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
	if code := errCodeOf(t, w); code != "hosts.host_required" {
		t.Errorf("错误码应说明 host 必填，实际 %s（%s）", code, w.Body.String())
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
	if code := errCodeOf(t, w); code != "hosts.agent_offline_upgrade" {
		t.Errorf("错误码应说明 Agent 不在线，实际 %s（%s）", code, w.Body.String())
	}
}

// 换绑：保留主机身份（名称/分组/组网地址/隧道期望态），清掉机器相关的
// SSH 凭据与 Agent 信息，并让旧凭据立刻失效、新 token 仍绑定同一条记录。
func TestAgentRebindKeepsHostIdentity(t *testing.T) {
	h := newHostSaveServer(t)
	seen := time.Now()
	host := model.SshHost{
		Name: "生产机", Group: "华东", Tags: "core",
		Host: "10.1.1.5", Port: 2222, Username: "root", AuthType: "password",
		PasswordEnc: "enc:pw", PrivateKeyEnc: "enc:key", PassphraseEnc: "enc:pass",
		AgentStatus: "online", AgentVersion: "1.6.5", AgentProto: "1", AgentID: "agent-old",
		AgentCaps: "metrics,tunnel", AgentLastSeen: &seen, RemoteIP: "203.0.113.9", Hostname: "old-box",
		Claimed: true, MeshIP: "10.10.0.9", TunnelEnabled: true, TunnelStatus: "up",
		TunnelName: "zj0", TunnelError: "old", TunnelRxBytes: 11, TunnelTxBytes: 22,
	}
	if err := h.db.Create(&host).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := h.db.Create(&model.DefenseCheck{HostID: host.ID, Kind: "ssh", State: "complete"}).Error; err != nil {
		t.Fatalf("create check: %v", err)
	}
	if err := h.db.Create(&model.AgentCommand{ID: "cmd-old", HostID: host.ID, Kind: "fw.apply", Status: "queued"}).Error; err != nil {
		t.Fatalf("create command: %v", err)
	}
	oldTok := h.s.Agent.IssueBootstrap(host.ID)
	if id, _, ok := h.s.Agent.ResolveToken(oldTok); !ok || id != host.ID {
		t.Fatalf("旧引导 token 应绑定主机 %d，实际 id=%d ok=%v", host.ID, id, ok)
	}

	w := h.do(t, http.MethodPost, "/api/hosts/"+strconv.Itoa(int(host.ID))+"/agent/rebind",
		map[string]any{"panelUrl": "https://panel.example.com"})
	if w.Code != http.StatusOK {
		t.Fatalf("换绑应成功，实际 %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID       uint              `json:"id"`
		Token    string            `json:"token"`
		Name     string            `json:"name"`
		MeshIP   string            `json:"meshIp"`
		Command  string            `json:"command"`
		Command2 map[string]string `json:"commands"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v %s", err, w.Body.String())
	}
	if resp.ID != host.ID || resp.Name != "生产机" || resp.MeshIP != "10.10.0.9" {
		t.Errorf("响应应回显主机身份: id=%d name=%q meshIp=%q", resp.ID, resp.Name, resp.MeshIP)
	}
	if resp.Token == "" || resp.Command == "" || len(resp.Command2) != 3 {
		t.Errorf("应返回新 token 与三平台命令: token=%q command=%q commands=%d", resp.Token, resp.Command, len(resp.Command2))
	}

	var got model.SshHost
	if err := h.db.First(&got, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	// 身份与管理态保留
	if got.Name != "生产机" || got.Group != "华东" || got.Tags != "core" {
		t.Errorf("名称/分组/标签应保留: name=%q group=%q tags=%q", got.Name, got.Group, got.Tags)
	}
	if got.MeshIP != "10.10.0.9" || !got.TunnelEnabled {
		t.Errorf("组网地址与隧道开关应保留: meshIp=%q tunnel=%v", got.MeshIP, got.TunnelEnabled)
	}
	if got.TunnelStatus != "pending" {
		t.Errorf("隧道应回到 pending 等新机器建链，实际 %q", got.TunnelStatus)
	}
	// 机器相关字段清空
	if got.Host != "" || got.Port != 0 || got.Username != "" || got.AuthType != "none" ||
		got.PasswordEnc != "" || got.PrivateKeyEnc != "" || got.PassphraseEnc != "" {
		t.Errorf("SSH 地址与凭据应清空: host=%q port=%d user=%q auth=%q", got.Host, got.Port, got.Username, got.AuthType)
	}
	if got.AgentStatus != "pending" || got.AgentVersion != "" || got.AgentProto != "" ||
		got.AgentID != "" || got.AgentCaps != "" || got.AgentLastSeen != nil || got.RemoteIP != "" || got.Hostname != "" {
		t.Errorf("旧机器 Agent 信息应清空: status=%q ver=%q id=%q hostname=%q", got.AgentStatus, got.AgentVersion, got.AgentID, got.Hostname)
	}
	if got.Claimed {
		t.Error("换绑后应回到待认领状态")
	}
	if got.TunnelName != "" || got.TunnelError != "" || got.TunnelRxBytes != 0 || got.TunnelTxBytes != 0 {
		t.Errorf("旧机器隧道运行时信息应清空: name=%q err=%q rx=%d tx=%d", got.TunnelName, got.TunnelError, got.TunnelRxBytes, got.TunnelTxBytes)
	}
	if got.TokenHash != "" {
		t.Error("旧机器长期凭据应作废")
	}
	// 旧引导 token 失效，新 token 仍是同一条主机记录
	if _, _, ok := h.s.Agent.ResolveToken(oldTok); ok {
		t.Error("旧引导 token 换绑后应失效")
	}
	if id, boot, ok := h.s.Agent.ResolveToken(resp.Token); !ok || id != host.ID || !boot {
		t.Errorf("新引导 token 应绑定主机 %d，实际 id=%d bootstrap=%v ok=%v", host.ID, id, boot, ok)
	}
	// 巡检结果属于旧机器
	var checks int64
	h.db.Model(&model.DefenseCheck{}).Where("host_id = ?", host.ID).Count(&checks)
	if checks != 0 {
		t.Errorf("旧机器巡检结果应清除，剩余 %d 条", checks)
	}
	var cmds int64
	h.db.Model(&model.AgentCommand{}).Where("host_id = ? AND status = ?", host.ID, "queued").Count(&cmds)
	if cmds != 0 {
		t.Errorf("旧机器排队指令应清除，剩余 %d 条", cmds)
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

// 认证方式切换：切到密钥保存后再编辑仍按密钥生效，切回密码可用新密码。
func TestSaveHostAuthTypeSwitch(t *testing.T) {
	h := newHostSaveServer(t)

	rec := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"name": "web1", "host": "10.0.0.1", "port": 22, "username": "root",
		"authType": "password", "password": "old-pass",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("新建失败: %d %s", rec.Code, rec.Body.String())
	}
	var saved model.SshHost
	if err := h.db.Where("host = ?", "10.0.0.1").First(&saved).Error; err != nil {
		t.Fatal(err)
	}

	rec = h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": saved.ID, "name": "web1-renamed", "host": "10.0.0.1", "port": 2222, "username": "ops",
		"authType": "key", "privateKey": "-----BEGIN OPENSSH PRIVATE KEY-----\nFAKEKEY\n",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("编辑保存失败: %d %s", rec.Code, rec.Body.String())
	}
	var after model.SshHost
	h.db.First(&after, saved.ID)
	if after.AuthType != "key" {
		t.Fatalf("切换密钥后 AuthType 应持久化为 key，实际 %q", after.AuthType)
	}
	if after.Name != "web1-renamed" || after.Port != 2222 || after.Username != "ops" {
		t.Fatalf("名称/端口/用户名未生效: %+v", after)
	}
	if after.PrivateKeyEnc == "" {
		t.Fatal("私钥未保存")
	}
	if after.PassphraseEnc != "" {
		t.Fatalf("无密码新私钥不应残留 passphrase: %q", after.PassphraseEnc)
	}

	rec = h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": saved.ID, "name": "web1-renamed", "host": "10.0.0.1", "port": 2222, "username": "ops",
		"authType": "password", "password": "brand-new-pass",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("切回密码保存失败: %s", rec.Body.String())
	}
	h.db.First(&after, saved.ID)
	if after.AuthType != "password" {
		t.Fatalf("切回密码后 AuthType 应为 password，实际 %q", after.AuthType)
	}
}

// 换不带密码的新私钥时清空旧 passphrase，防解析失败。
func TestSaveHostClearsStalePassphrase(t *testing.T) {
	h := newHostSaveServer(t)
	h.db.Create(&model.SshHost{
		Name: "k", Host: "10.0.0.2", Port: 22, Username: "root", AuthType: "key", AgentStatus: "none",
		PrivateKeyEnc: "enc-key", PassphraseEnc: h.s.box.SealCtx(pkg.CtxSSHPassphrase, "old-phrase"),
	})
	var saved model.SshHost
	h.db.Where("host = ?", "10.0.0.2").First(&saved)

	rec := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": saved.ID, "name": "k", "host": "10.0.0.2", "port": 22, "username": "root",
		"authType": "key", "privateKey": "NEW-PRIVATE-KEY-NO-PASS", "passphrase": "",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("保存失败: %s", rec.Body.String())
	}
	h.db.First(&saved, saved.ID)
	if saved.PassphraseEnc != "" {
		t.Fatal("换新私钥未填口令时应清空旧 PassphraseEnc")
	}
}

// 纯 Agent 主机（authType=none）有地址时编辑也不能被改成 password，且列表能看到改名结果。
func TestSaveHostKeepsPureAgentHost(t *testing.T) {
	h := newHostSaveServer(t)
	h.db.Create(&model.SshHost{
		Name: "agent-only", Host: "10.0.0.3", Port: 22, Username: "root", AuthType: "none", AgentStatus: "online",
	})
	var saved model.SshHost
	h.db.Where("host = ?", "10.0.0.3").First(&saved)

	rec := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": saved.ID, "name": "agent-only-renamed", "host": "10.0.0.3", "port": 22, "username": "root",
		"authType": "none",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("none 保存失败: %s", rec.Body.String())
	}
	h.db.First(&saved, saved.ID)
	if saved.AuthType != "none" || saved.Name != "agent-only-renamed" {
		t.Fatalf("none 被错误改写: %+v", saved)
	}

	rec = h.do(t, http.MethodGet, "/api/hosts", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "agent-only-renamed") {
		t.Fatalf("主机列表应包含纯 Agent 主机: %s", rec.Body.String())
	}
}

// 新建/切换认证方式必须带对应凭据；同方式编辑留空表示沿用已存凭据；新建不允许 none。
func TestSaveHostCredentialRules(t *testing.T) {
	h := newHostSaveServer(t)

	cases := []struct {
		name string
		body map[string]any
		code string
	}{
		{"新建密码主机缺密码", map[string]any{"name": "p", "host": "10.0.0.4", "authType": "password"}, "hosts.password_required"},
		{"新建密钥主机缺私钥", map[string]any{"name": "k", "host": "10.0.0.5", "authType": "key"}, "hosts.private_key_required"},
		{"新建不允许 none", map[string]any{"name": "a", "host": "10.0.0.6", "authType": "none"}, "hosts.auth_invalid"},
	}
	for _, tc := range cases {
		w := h.do(t, http.MethodPost, "/api/hosts", tc.body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d: %s", tc.name, w.Code, w.Body.String())
		}
		if got := errCodeOf(t, w); got != tc.code {
			t.Errorf("%s 错误码应为 %s，实际 %s", tc.name, tc.code, got)
		}
	}

	// 新建省略用户名时默认 root
	w := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"name": "web", "host": "10.0.0.7", "authType": "password", "password": "pw",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("创建失败: %d %s", w.Code, w.Body.String())
	}
	var saved model.SshHost
	h.db.Where("host = ?", "10.0.0.7").First(&saved)
	if saved.Username != "root" {
		t.Errorf("省略用户名应默认 root，实际 %q", saved.Username)
	}
	encPw := saved.PasswordEnc

	// 同方式编辑留空密码沿用已存凭据；切换认证方式则必须给新凭据
	w = h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": saved.ID, "name": "web2", "host": "10.0.0.7", "username": "root", "authType": "password",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("留空密码编辑应成功: %d %s", w.Code, w.Body.String())
	}
	h.db.First(&saved, saved.ID)
	if saved.PasswordEnc != encPw || saved.Name != "web2" {
		t.Errorf("留空密码应保持原凭据并更新名称: %+v", saved)
	}
	w = h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"id": saved.ID, "name": "web2", "host": "10.0.0.7", "username": "root", "authType": "key",
	})
	if w.Code != http.StatusBadRequest || errCodeOf(t, w) != "hosts.private_key_required" {
		t.Fatalf("切密钥缺私钥应 400，实际 %d: %s", w.Code, w.Body.String())
	}
}
