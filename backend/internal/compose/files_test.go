package compose

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/site"
)

// TestDiscoverComposeFiles 一级固定名优先，二级取 docker-compose.<name>.yml；
// override/example 这类不参与执行的文件必须排除。
func TestDiscoverComposeFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services:\n  web:\n    image: nginx:1\n    ports:\n      - \"8080:80\"\n")
	writeFile(t, filepath.Join(dir, "docker-compose.asr.yml"), "services:\n  asr:\n    image: asr:1\n    ports:\n      - \"9001:8000\"\n")
	writeFile(t, filepath.Join(dir, "docker-compose.site.ghcr.yml"), "services:\n  site:\n    image: site:1\n")
	writeFile(t, filepath.Join(dir, "docker-compose.override.yml"), "services:\n  web:\n    environment:\n      A: b\n")
	writeFile(t, filepath.Join(dir, "docker-compose.example.yml"), "services: {}\n")
	writeFile(t, filepath.Join(dir, "zjpanel.json"), "{}")

	files, err := discoverComposeFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("文件数异常: %+v", files)
	}
	if files[0].File != "docker-compose.yml" || !files[0].Primary {
		t.Fatalf("一级识别异常: %+v", files[0])
	}
	if got := []string{files[1].File, files[2].File}; got[0] != "docker-compose.asr.yml" || got[1] != "docker-compose.site.ghcr.yml" {
		t.Fatalf("二级文件未按名排序: %v", got)
	}
	if len(files[1].Services) != 1 || files[1].Services[0].Name != "asr" {
		t.Fatalf("二级服务解析异常: %+v", files[1].Services)
	}
}

// TestDiscoverComposeFilesPromotesVariant 目录只有二级变体时，第一个（按名排序）提升为一级。
func TestDiscoverComposeFilesPromotesVariant(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "docker-compose.tts.yml"), "services:\n  tts:\n    image: tts:1\n")
	writeFile(t, filepath.Join(dir, "docker-compose.asr.yml"), "services:\n  asr:\n    image: asr:1\n")

	files, err := discoverComposeFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].File != "docker-compose.asr.yml" || !files[0].Primary {
		t.Fatalf("变体提升异常: %+v", files)
	}
	if files[1].File != "docker-compose.tts.yml" || files[1].Primary {
		t.Fatalf("提升后其余文件应保持二级: %+v", files[1])
	}
	// 解析入口也应以提升后的一级为准
	f, err := parseCompose(dir)
	if err != nil || len(f.Services) != 1 || f.Services["asr"].Image != "asr:1" {
		t.Fatalf("parseCompose 未使用提升后的一级: %+v err=%v", f, err)
	}
}

// TestActionArgsPerFile 二级只 -f 自身文件；非法文件名/不存在的文件必须拒绝。
func TestActionArgsPerFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services:\n  web:\n    image: nginx:1\n")
	writeFile(t, filepath.Join(dir, "docker-compose.tts.yml"), "services:\n  tts:\n    image: tts:1\n")
	svc := New(&pkg.Config{ComposeRoot: dir}, nil, nil, nil)
	rec := &model.ComposeProject{Dir: dir}

	args, err := svc.actionArgs(rec, "docker-compose.tts.yml", "up")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "docker-compose.tts.yml")
	if len(args) != 5 || args[0] != "compose" || args[1] != "-f" || args[2] != want {
		t.Fatalf("二级启动参数异常: %v", args)
	}
	// 空 = 一级
	args, err = svc.actionArgs(rec, "", "down")
	if err != nil || args[2] != filepath.Join(dir, "docker-compose.yml") {
		t.Fatalf("一级启动参数异常: %v err=%v", args, err)
	}
	if _, err := svc.actionArgs(rec, "../evil.yml", "up"); err == nil {
		t.Fatal("路径穿越文件名未被拒绝")
	}
	if _, err := svc.actionArgs(rec, "docker-compose.nope.yml", "up"); err == nil {
		t.Fatal("不存在的文件名未被拒绝")
	}
}

// TestDeclFilePerSite 声明文件：顶层 file = 一级；多文件项目里每个站点都显式写 sites[].file，
// 按声明恢复后站点归属文件正确，且一级站点落库为空串（空串 = 一级）。
func TestDeclFilePerSite(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services:\n  web:\n    image: nginx:1\n    ports:\n      - \"8080:80\"\n")
	writeFile(t, filepath.Join(dir, "docker-compose.tts.yml"), "services:\n  tts:\n    image: tts:1\n    ports:\n      - \"9001:8000\"\n")

	cfg := &pkg.Config{ComposeRoot: root, NginxPrefix: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(cfg.NginxPrefix, "sites-available"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "decl.db")), &gorm.Config{})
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
	ng := nginx.New(cfg)
	siteSvc := site.New(cfg, db, ng)
	svc := New(cfg, db, siteSvc, nil)

	rec := model.ComposeProject{Name: "demo", Dir: dir}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	primarySite := model.Site{Domain: "a.example.com", Type: "proxy", Upstream: "127.0.0.1:8080", ComposeProjectID: &rec.ID}
	ttsSite := model.Site{Domain: "b.example.com", Type: "proxy", Upstream: "127.0.0.1:9001", ComposeProjectID: &rec.ID, ComposeFile: "docker-compose.tts.yml"}
	if err := db.Create(&primarySite).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&ttsSite).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.WriteDecl(rec.ID); err != nil {
		t.Fatal(err)
	}
	decl, err := svc.ReadDecl(dir)
	if err != nil || decl == nil {
		t.Fatalf("读声明失败: %v", err)
	}
	if decl.File != "docker-compose.yml" {
		t.Fatalf("顶层 file 异常: %q", decl.File)
	}
	byDomain := map[string]DeclSite{}
	for _, ds := range decl.Sites {
		byDomain[ds.Domain] = ds
	}
	if byDomain["a.example.com"].File != "docker-compose.yml" {
		t.Fatalf("多文件项目一级站点 file 异常: %+v", byDomain["a.example.com"])
	}
	if byDomain["b.example.com"].File != "docker-compose.tts.yml" {
		t.Fatalf("二级站点 file 异常: %+v", byDomain["b.example.com"])
	}

	// 清掉站点后按声明恢复：二级站点回到 tts 文件，一级站点回空串
	if err := db.Where("compose_project_id = ?", rec.ID).Delete(&model.Site{}).Error; err != nil {
		t.Fatal(err)
	}
	created, _, err := svc.ImportDecl(dir)
	if err != nil {
		t.Fatal(err)
	}
	if created != 2 {
		t.Fatalf("恢复站点数异常: %d", created)
	}
	var got []model.Site
	db.Where("compose_project_id = ?", rec.ID).Find(&got)
	files := map[string]string{}
	for _, st := range got {
		files[st.Domain] = st.ComposeFile
	}
	if files["a.example.com"] != "" || files["b.example.com"] != "docker-compose.tts.yml" {
		t.Fatalf("恢复后文件归属异常: %+v", files)
	}
}
