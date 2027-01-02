package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin"
)

// 从真实 Gin 路由验证授权边界。此测试二进制不是插件 worker，整个预览/安装/设置流程不得运行代码。
func TestPluginApprovalRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.PluginRecord{}, &model.PluginSetting{}, &model.PluginRevision{}, &model.PluginDiagnostic{}, &model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	cfg := &pkg.Config{DataDir: t.TempDir()}
	auth := middleware.NewAuth(func(uint) (string, bool) { return pkg.PwFingerprint("fixture"), true })
	s := &Server{cfg: cfg, db: db, r: gin.New(), auth: auth, box: pkg.NewSecretBox([]byte(pkg.RandomHex(16)))}
	s.Plugins = plugin.New(cfg, db, s.box, bus.New(), mcp.NewRegistry(), certdns.NewDNSRegistry(), targets.NewTargetRegistry(), nil, nil)
	defer s.Plugins.StopAll()
	s.registerPluginRoutes()
	login := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(login)
	c.Request = httptest.NewRequest("POST", "/login", nil)
	auth.Login(c, 1, "admin", "fixture")
	cookies := login.Result().Cookies()
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for file, content := range map[string]string{
		"plugin.yaml": "id: sample\nname: Sample\nversion: 1.0.0\npermissions: [ui, events]\nsettings:\n  - {key: secret, type: password}\n  - {key: label, type: text}\n",
		"main.go":     "package main\n",
	} {
		entry, err := zw.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	file, err := mw.CreateFormFile("file", "sample.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err = mw.Close(); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		data, content := []byte(body), "application/json"
		if body == "zip" {
			data, content = form.Bytes(), mw.FormDataContentType()
		}
		req := httptest.NewRequest(method, "/api/plugins"+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", content)
		if want != http.StatusUnauthorized {
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
		}
		w := httptest.NewRecorder()
		s.r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	request("POST", "/sample/approval", `{"revoke":true}`, 401)
	request("GET", "/sample/logs", "", 401)
	request("GET", "/sample/history", "", 401)
	request("GET", "/sample/diagnostics", "", 401)
	request("POST", "/sample/rollback", `{}`, 401)
	request("POST", "/sample/policy", `{}`, 401)
	var info plugin.Preview
	if err := json.Unmarshal(request("POST", "/inspect", "zip", 200), &info); err != nil || info.Manifest == nil || info.ID != "sample" || len(info.Digest) != 64 {
		t.Fatal("预览数据不完整", err)
	}
	request("POST", "/install?digest=stale", "zip", 400)
	request("POST", "/install?digest="+info.Digest, "zip", 200)
	request("POST", "/sample/enable", "", 400)
	request("POST", "/sample/approval", `{}`, 400)
	request("POST", "/sample/approval", `{"digest":"stale"}`, 400)
	request("POST", "/sample/approval", `{"digest":"`+info.Digest+`"}`, 200)
	request("GET", "/sample/history", "", 200)
	request("GET", "/sample/diagnostics", "", 200)
	request("POST", "/sample/rollback", `{}`, 400)
	request("POST", "/sample/policy", `{"digest":"`+info.Digest+`","autoRestart":false,"scope":{}}`, 400)
	request("POST", "/sample/policy", `{"digest":"`+info.Digest+`","autoRestart":false,"scope":{"hosts":null,"events":[],"domains":null}}`, 200)
	request("PUT", "/sample/settings", `{"secret":"example","label":"v2:demo"}`, 200)
	var view struct {
		Values map[string]string `json:"values"`
	}
	if err := json.Unmarshal(request("GET", "/sample/settings", "", 200), &view); err != nil || view.Values["secret"] != plugin.PasswordMask || view.Values["label"] != "v2:demo" {
		t.Fatal("密码未正确掩码", err)
	}
	items := s.Plugins.List()
	if len(items) != 1 || !items[0].Approved || items[0].Enabled || items[0].Running || items[0].AutoRestart || items[0].Scope.Events == nil {
		t.Fatal("授权或保存设置错误启动了插件")
	}
	request("POST", "/sample/approval", `{"revoke":true}`, 200)
	if s.Plugins.List()[0].Approved {
		t.Fatal("授权未撤销")
	}
	request("DELETE", "/sample", "", 200)
	var count int64
	if err := db.Model(&model.AuditLog{}).Where("action IN ?", []string{"plugin.approve", "plugin.revoke"}).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("缺少授权或撤销审计", err)
	}
}

func TestPluginAutoUpdateSettingRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.AutoMigrate(&model.Setting{}, &model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	auth := middleware.NewAuth(func(uint) (string, bool) { return pkg.PwFingerprint("fixture"), true })
	s := &Server{db: db, r: gin.New(), auth: auth}
	s.registerSettingsRoutes()
	login := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(login)
	c.Request = httptest.NewRequest("POST", "/login", nil)
	auth.Login(c, 1, "admin", "fixture")
	cookies := login.Result().Cookies()
	do := func(method, body string, want int) string {
		req := httptest.NewRequest(method, "/api/settings/plugins", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, body, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	if got := do("GET", "", 200); !strings.Contains(got, `"autoUpdate":true`) {
		t.Fatalf("默认应开启插件自动更新: %s", got)
	}
	if got := do("PUT", `{"autoUpdate":false}`, 200); !strings.Contains(got, `"autoUpdate":false`) {
		t.Fatalf("关闭失败: %s", got)
	}
	if got := do("GET", "", 200); !strings.Contains(got, `"autoUpdate":false`) {
		t.Fatalf("关闭未持久化: %s", got)
	}
	do("PUT", `{}`, 400)
}
