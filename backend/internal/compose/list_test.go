package compose

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// TestListProjectsExposesSites 覆盖「应用有容器但列表看不到关联网站」的根因修复：
// ListProjects 必须按 sites.compose_project_id 返回关联网站与 siteCount，
// 并给出声明文件状态，AI 运维才能判断应用是否缺少网站归属。
func TestListProjectsExposesSites(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services:\n  web:\n    image: nginx:1\n    ports:\n      - \"8080:80\"\n")

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "list.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, derr := db.DB(); derr == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(&model.ComposeProject{}, &model.Site{}); err != nil {
		t.Fatal(err)
	}
	rec := model.ComposeProject{Name: "demo", Dir: dir, Services: "[]", Files: "[]"}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	linked := model.Site{Domain: "a.example.com", Type: "proxy", Upstream: "127.0.0.1:8080", ComposeProjectID: &rec.ID}
	if err := db.Create(&linked).Error; err != nil {
		t.Fatal(err)
	}
	// 未归属站点不应出现在应用列表里
	if err := db.Create(&model.Site{Domain: "loose.example.com", Type: "proxy", Upstream: "127.0.0.1:9000"}).Error; err != nil {
		t.Fatal(err)
	}

	svc := New(&pkg.Config{ComposeRoot: root}, db, nil, nil)
	list, err := svc.ListProjects()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("应用数量异常: %+v", list)
	}
	if got := list[0]["siteCount"]; got != 1 {
		t.Fatalf("siteCount = %v, want 1", got)
	}
	sites, ok := list[0]["sites"].([]map[string]any)
	if !ok || len(sites) != 1 {
		t.Fatalf("sites 未返回或数量异常: %+v", list[0]["sites"])
	}
	if sites[0]["domain"] != linked.Domain || sites[0]["upstream"] != linked.Upstream {
		t.Fatalf("关联网站内容异常: %+v", sites[0])
	}
	if list[0]["hasDecl"] != false || list[0]["declSiteCount"] != 0 {
		t.Fatalf("无声明时状态异常: hasDecl=%v declSiteCount=%v", list[0]["hasDecl"], list[0]["declSiteCount"])
	}

	// 写出声明后：hasDecl=true，declSiteCount 与关联网站数一致
	if err := svc.WriteDecl(rec.ID); err != nil {
		t.Fatal(err)
	}
	list, err = svc.ListProjects()
	if err != nil {
		t.Fatal(err)
	}
	if list[0]["hasDecl"] != true || list[0]["declSiteCount"] != 1 {
		t.Fatalf("声明状态异常: hasDecl=%v declSiteCount=%v", list[0]["hasDecl"], list[0]["declSiteCount"])
	}
}