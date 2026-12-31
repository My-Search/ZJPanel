package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

func newSshHostSaveServer(t *testing.T) *hostSaveServer {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.SshHost{}, &model.AuditLog{}, &model.AgentBootstrap{}, &model.HostCheck{}, &model.AgentCommand{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	box := pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	auth := middleware.NewAuth(func(uint) (string, bool) { return pkg.PwFingerprint("fp"), true })
	r.POST("/test-login", func(c *gin.Context) { auth.Login(c, 1, "admin", "fp") })
	s := &Server{
		db: db, r: r, box: box, auth: auth,
		Agent: agent.New(&pkg.Config{Port: 9000, DataDir: t.TempDir()}, db, box, ws.NewHub(), bus.New()),
	}
	s.registerSshRoutes()
	s.registerHostRoutes()
	return &hostSaveServer{s: s, db: db, auth: auth}
}

// TestSshHostSaveAuthTypeSwitch 回归「切换为密钥登录保存，再编辑仍显示密码」。
func TestSshHostSaveAuthTypeSwitch(t *testing.T) {
	h := newSshHostSaveServer(t)

	// 1. 新建密码认证主机
	rec := h.do(t, http.MethodPost, "/api/ssh/hosts", map[string]any{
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

	// 2. 编辑切换为密钥登录，同时改名称/端口/用户名
	rec = h.do(t, http.MethodPost, "/api/ssh/hosts", map[string]any{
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

	// 3. 密钥无密码且原无 passphrase，再次保存留空不应产生 passphrase
	if after.PassphraseEnc != "" {
		t.Fatalf("无密码新私钥不应残留 passphrase: %q", after.PassphraseEnc)
	}

	// 4. 从 key 切回 password（不传新密码时已有旧密码可复用），再传新密码更新
	rec = h.do(t, http.MethodPost, "/api/ssh/hosts", map[string]any{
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

// TestSshHostSaveClearsStalePassphrase 换不带密码的新私钥时清空旧 passphrase，防解析失败。
func TestSshHostSaveClearsStalePassphrase(t *testing.T) {
	h := newSshHostSaveServer(t)
	h.db.Create(&model.SshHost{
		Name: "k", Host: "10.0.0.2", Port: 22, Username: "root", AuthType: "key", AgentStatus: "none",
		PrivateKeyEnc: "enc-key", PassphraseEnc: h.s.box.SealCtx(pkg.CtxSSHPassphrase, "old-phrase"),
	})
	var saved model.SshHost
	h.db.Where("host = ?", "10.0.0.2").First(&saved)

	// 模拟先前设过口令，之后换了一把无口令的新私钥
	rec := h.do(t, http.MethodPost, "/api/ssh/hosts", map[string]any{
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

// TestSshHostSaveNoneAndList 纯 Agent 主机（authType=none）编辑不被强制改成 password。
func TestSshHostSaveNoneAndList(t *testing.T) {
	h := newSshHostSaveServer(t)
	h.db.Create(&model.SshHost{
		Name: "agent-only", Host: "10.0.0.3", Port: 22, Username: "root", AuthType: "none", AgentStatus: "online",
	})
	var saved model.SshHost
	h.db.Where("host = ?", "10.0.0.3").First(&saved)

	rec := h.do(t, http.MethodPost, "/api/ssh/hosts", map[string]any{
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

	rec = h.do(t, http.MethodGet, "/api/ssh/hosts", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "agent-only-renamed") {
		t.Fatalf("终端页列表应包含纯 Agent 主机: %s", rec.Body.String())
	}
}

func TestApplyHostSecretFieldsNewPasswordKeepsExistingKey(t *testing.T) {
	box := pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	h := &model.SshHost{PrivateKeyEnc: "keep-key", PassphraseEnc: "keep-pass"}
	applyHostSecretFields(box, h, "new-pass", "", "")
	if h.PrivateKeyEnc != "keep-key" || h.PassphraseEnc != "keep-pass" || h.PasswordEnc == "" {
		t.Fatalf("仅改密码不应清空已存私钥/口令: %+v", h)
	}
}
