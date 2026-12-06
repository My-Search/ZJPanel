package compose

import (
	"os"
	"path/filepath"
	"testing"

	"zjpanel/backend/internal/model"
)

// 取消关联：站点保留、只清空归属；zjpanel.json 同步移除；项目 imported/site_id 跟随剩余站点。
func TestUnlinkKeepsSiteAndRewritesDecl(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "name: shop\nservices:\n  web:\n    image: nginx:1\n")

	db := adoptTestDB(t)
	rec := model.ComposeProject{Name: "shop", Dir: dir, Services: "[]", Files: "[]", Imported: true}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	kept := model.Site{Domain: "keep.example.com", Type: "proxy", Upstream: "127.0.0.1:8080", ComposeProjectID: &rec.ID}
	gone := model.Site{Domain: "gone.example.com", Type: "proxy", Upstream: "127.0.0.1:8081", ComposeProjectID: &rec.ID}
	other := model.Site{Domain: "other.example.com", Type: "proxy", Upstream: "127.0.0.1:9999"}
	for _, st := range []*model.Site{&kept, &gone, &other} {
		if err := db.Create(st).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := New(nil, db, nil, nil)
	n, skipped, err := svc.Unlink(rec.ID, []uint{gone.ID})
	if err != nil || n != 1 || len(skipped) != 0 {
		t.Fatalf("取消关联失败: n=%d skipped=%v err=%v", n, skipped, err)
	}

	var got model.Site
	if err := db.First(&got, gone.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ComposeProjectID != nil || got.ComposeFile != "" {
		t.Fatalf("站点应保留但归属已清空: %+v", got)
	}
	got = model.Site{}
	if err := db.First(&got, kept.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ComposeProjectID == nil || *got.ComposeProjectID != rec.ID {
		t.Fatalf("未取消关联的站点归属不应变化: %+v", got)
	}

	decl, err := svc.ReadDecl(dir)
	if err != nil {
		t.Fatal(err)
	}
	if decl == nil || len(decl.Sites) != 1 || decl.Sites[0].Domain != "keep.example.com" {
		t.Fatalf("zjpanel.json 应只保留未取消关联的站点: %+v", decl)
	}

	var proj model.ComposeProject
	if err := db.First(&proj, rec.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !proj.Imported || proj.SiteID == nil || *proj.SiteID != kept.ID {
		t.Fatalf("项目 imported/site_id 应跟随剩余站点: imported=%v siteID=%v", proj.Imported, proj.SiteID)
	}

	if _, _, err := svc.Unlink(rec.ID, []uint{other.ID}); err == nil {
		t.Fatal("不属于该应用的站点应报错")
	}
}
