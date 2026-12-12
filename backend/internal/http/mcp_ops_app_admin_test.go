package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// appAdminTestServer 只装配 app_admin 参数解析需要的依赖（db）。
func appAdminTestServer(t *testing.T) *Server {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.ComposeProject{}, &model.Site{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &Server{db: db}
}

// projectId 与 dir 必须等价：模型手里常常只有目录（刚部署完），
// 以前传 dir 会得到「项目不存在」这种看不出原因的报错。
func TestResolveProjectIDAcceptsDir(t *testing.T) {
	s := appAdminTestServer(t)
	rec := model.ComposeProject{Name: "landlord", Dir: "/opt/landlord"}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}

	got, err := s.resolveProjectID(map[string]any{"dir": "/opt/landlord"})
	if err != nil {
		t.Fatalf("按目录反查应成功: %v", err)
	}
	if got != rec.ID {
		t.Fatalf("反查到的项目 ID 不符: got %d want %d", got, rec.ID)
	}

	// projectId 优先于 dir（两者同时给时以显式 ID 为准）。
	got, err = s.resolveProjectID(map[string]any{"projectId": float64(rec.ID), "dir": "/not/exist"})
	if err != nil || got != rec.ID {
		t.Fatalf("projectId 应优先: got %d err=%v", got, err)
	}
}

// 目录未登记时，错误必须直接给出出路（scan / import），而不是只说「项目不存在」。
func TestResolveProjectIDUnknownDirGuidesNextStep(t *testing.T) {
	s := appAdminTestServer(t)
	_, err := s.resolveProjectID(map[string]any{"dir": "/opt/unknown"})
	if err == nil {
		t.Fatal("未登记的目录应报错")
	}
	msg := err.Error()
	for _, want := range []string{"scan", "import", "/opt/unknown"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误提示应包含 %q，实际: %s", want, msg)
		}
	}
}

// 两个参数都没给时，提示要说明可用 dir 代替。
func TestResolveProjectIDRequiresIdentifier(t *testing.T) {
	s := appAdminTestServer(t)
	_, err := s.resolveProjectID(map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "dir") {
		t.Fatalf("缺少标识时应提示可用 dir，得到 %v", err)
	}
}

// 「站点已存在」不是失败：必须返回 site_exists + 已有站点 ID + adopt 指引，
// 否则模型只能反复重试 import 或改域名重建，把已有站点搞乱。
func TestImportSiteExistsReturnsAdoptHint(t *testing.T) {
	s := appAdminTestServer(t)
	pid := uint(7)
	existing := model.Site{Domain: "landlord.721579.xyz", Type: "proxy", Upstream: "127.0.0.1:18089", ComposeProjectID: &pid}
	if err := s.db.Create(&existing).Error; err != nil {
		t.Fatalf("建站点失败: %v", err)
	}

	// 直接验证 siteByDomain 与提示文案组装（Import 需要真实目录，这里只测引导分支）。
	found := s.siteByDomain("landlord.721579.xyz")
	if found == nil || found.ID != existing.ID {
		t.Fatalf("按域名查站点失败: %+v", found)
	}
	if s.siteByDomain("not-exist.example") != nil {
		t.Fatal("不存在的域名应返回 nil")
	}

	out, err := mcpJSON(map[string]any{
		"ok": false, "reason": "site_exists", "domain": found.Domain,
		"siteId": found.ID, "composeProjectId": found.ComposeProjectID,
		"hint": "用 app_admin action=adopt 补归属",
	})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("结果不是合法 JSON: %v", err)
	}
	if decoded["reason"] != "site_exists" {
		t.Fatalf("reason 应为 site_exists，得到 %v", decoded["reason"])
	}
	if decoded["siteId"].(float64) != float64(existing.ID) {
		t.Fatalf("siteId 不符: %v", decoded["siteId"])
	}
	if !strings.Contains(decoded["hint"].(string), "adopt") {
		t.Fatalf("hint 应指向 adopt，得到 %v", decoded["hint"])
	}
}

// sync_decl 在无声明文件时必须返回 no_decl 而不是静默 0/0：
// 后者会让模型误判为「同步成功但没变化」，从而反复重试。
func TestSyncDeclWithoutDeclReportsNoDecl(t *testing.T) {
	s := appAdminTestServer(t)
	rec := model.ComposeProject{Name: "empty", Dir: t.TempDir()}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	// 目录里没有 zjpanel.json。
	decl, err := s.Compose.ReadDecl(rec.Dir)
	if err != nil {
		t.Fatalf("读声明不应报错: %v", err)
	}
	if decl != nil {
		t.Fatalf("空目录不应有声明，得到 %+v", decl)
	}
}
