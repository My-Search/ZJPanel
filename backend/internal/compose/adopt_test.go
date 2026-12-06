package compose

import (
	"os"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// 「关联已有网站」：端口命中（compose 文件 / 运行中容器）判疑似并置顶，无归属站点全部列出。
func TestAdoptCandidatesAndAdopt(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), `name: shop
services:
  web:
    image: nginx:1
    ports:
      - "8080:80"
  api:
    image: app:1
    ports:
      - "127.0.0.1:9001:9000"
`)

	db := adoptTestDB(t)
	rec := model.ComposeProject{Name: "shop", Dir: dir, Services: "[]", Files: "[]"}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	sites := []model.Site{
		{Domain: "shop.example.com", Type: "proxy", Upstream: "127.0.0.1:8080"},   // 命中 web 发布端口
		{Domain: "api.example.com", Type: "proxy", Upstream: "127.0.0.1:9001/v1"}, // 命中 api（带路径前缀）
		{Domain: "other.example.com", Type: "proxy", Upstream: "127.0.0.1:7777"},  // 无关
		{Domain: "static.example.com", Type: "static", Root: filepath.Join(dir, "dist")},
		{Domain: "taken.example.com", Type: "proxy", Upstream: "127.0.0.1:8080", ComposeProjectID: &rec.ID},
	}
	for i := range sites {
		if err := db.Create(&sites[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := New(nil, db, nil, nil)
	// 容器线索：web 容器把 8080 发布到宿主机（容器名带前导斜杠，与 docker 列表一致）
	svc.SetContainerPortProvider(func() ([]ContainerPort, error) {
		return []ContainerPort{{Project: "shop", Dir: dir, Name: "/shop-web-1", Public: 8080, Private: 80}}, nil
	})

	cands, err := svc.AdoptCandidates(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 4 {
		t.Fatalf("已有归属的站点不应出现在候选里，got %d: %+v", len(cands), cands)
	}
	// 疑似在前，且组内按域名排序
	wantOrder := []string{"api.example.com", "shop.example.com", "static.example.com", "other.example.com"}
	for i, d := range wantOrder {
		if cands[i].Domain != d {
			t.Fatalf("候选顺序错误，第 %d 个应为 %s，got %s（全部：%+v）", i, d, cands[i].Domain, cands)
		}
	}
	byDomain := map[string]AdoptCandidate{}
	for _, c := range cands {
		byDomain[c.Domain] = c
	}
	if c := byDomain["shop.example.com"]; !c.Suspected || !c.Running || c.Service != "web" {
		t.Fatalf("端口 8080 应同时命中 compose 文件与运行中容器: %+v", c)
	}
	if c := byDomain["api.example.com"]; !c.Suspected || c.Running || c.Service != "api" || c.Port != "9001" {
		t.Fatalf("带路径前缀的 upstream 端口应正确解析: %+v", c)
	}
	if c := byDomain["static.example.com"]; !c.Suspected {
		t.Fatalf("静态目录在应用目录内应判疑似: %+v", c)
	}
	if c := byDomain["other.example.com"]; c.Suspected {
		t.Fatalf("无关站点不应判疑似: %+v", c)
	}

	// 关联：只补归属，反代目标/SSL/维护状态保持不变
	adopted, skipped, err := svc.Adopt(rec.ID, []uint{sites[0].ID, sites[3].ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	if adopted != 2 || len(skipped) != 0 {
		t.Fatalf("adopted=%d skipped=%v", adopted, skipped)
	}
	var st model.Site
	if err := db.First(&st, sites[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if st.ComposeProjectID == nil || *st.ComposeProjectID != rec.ID || st.ComposeFile != "" {
		t.Fatalf("一级文件归属应落库且 compose_file 为空: %+v", st)
	}
	if st.Upstream != "127.0.0.1:8080" || st.Type != "proxy" {
		t.Fatalf("关联不应改动反代目标: %+v", st)
	}
	var after model.ComposeProject
	if err := db.First(&after, rec.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !after.Imported || after.SiteID == nil {
		t.Fatalf("关联后 imported/site_id 应跟随: %+v", after)
	}
	// 声明文件已写出：两个新关联站点 + 项目原有站点
	decl, err := svc.ReadDecl(dir)
	if err != nil || decl == nil {
		t.Fatalf("应写出 zjpanel.json: %v %+v", err, decl)
	}
	declared := map[string]bool{}
	for _, ds := range decl.Sites {
		declared[ds.Domain] = true
	}
	for _, d := range []string{"shop.example.com", "static.example.com", "taken.example.com"} {
		if !declared[d] {
			t.Fatalf("声明应包含 %s，got %+v", d, decl.Sites)
		}
	}
	// 候选里不再出现已关联站点
	cands, err = svc.AdoptCandidates(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.Domain == "shop.example.com" || c.Domain == "static.example.com" {
			t.Fatalf("已关联站点仍在候选里: %+v", c)
		}
	}
}

// 已归属其它应用的站点必须拒绝关联（避免悄悄改归属）。
func TestAdoptRejectsForeignSite(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services:\n  web:\n    image: nginx:1\n    ports:\n      - \"8080:80\"\n")

	db := adoptTestDB(t)
	owner := model.ComposeProject{Name: "other", Dir: filepath.Join(root, "other")}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	rec := model.ComposeProject{Name: "alpha", Dir: dir}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	foreign := model.Site{Domain: "x.example.com", Type: "proxy", Upstream: "127.0.0.1:8080", ComposeProjectID: &owner.ID}
	if err := db.Create(&foreign).Error; err != nil {
		t.Fatal(err)
	}

	svc := New(nil, db, nil, nil)
	adopted, skipped, err := svc.Adopt(rec.ID, []uint{foreign.ID}, "")
	if err == nil {
		t.Fatalf("关联其它应用的站点应报错")
	}
	if adopted != 0 || len(skipped) != 1 || skipped[0] != "x.example.com" {
		t.Fatalf("adopted=%d skipped=%v err=%v", adopted, skipped, err)
	}
	var st model.Site
	db.First(&st, foreign.ID)
	if st.ComposeProjectID == nil || *st.ComposeProjectID != owner.ID {
		t.Fatalf("归属不应被改写: %+v", st)
	}
}

// 二级文件关联：compose_file 落所选文件名，一级仍为空串。
func TestAdoptSecondaryFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "multi")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services:\n  web:\n    image: nginx:1\n")
	writeFile(t, filepath.Join(dir, "docker-compose.asr.yml"), "services:\n  asr:\n    image: asr:1\n    ports:\n      - \"9100:9000\"\n")

	db := adoptTestDB(t)
	rec := model.ComposeProject{Name: "multi", Dir: dir}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	st := model.Site{Domain: "asr.example.com", Type: "proxy", Upstream: "127.0.0.1:9100"}
	if err := db.Create(&st).Error; err != nil {
		t.Fatal(err)
	}

	svc := New(nil, db, nil, nil)
	cands, err := svc.AdoptCandidates(rec.ID)
	if err != nil || len(cands) != 1 || !cands[0].Suspected || cands[0].Service != "asr" {
		t.Fatalf("二级文件端口也应参与疑似判定: %v %+v", err, cands)
	}
	if _, _, err := svc.Adopt(rec.ID, []uint{st.ID}, "docker-compose.asr.yml"); err != nil {
		t.Fatal(err)
	}
	var got model.Site
	db.First(&got, st.ID)
	if got.ComposeFile != "docker-compose.asr.yml" {
		t.Fatalf("二级文件关联应记录文件名: %+v", got)
	}
}

func adoptTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := reconcileTestDB(t)
	return db
}

// 端口建议：未绑定网站的发布端口排在前面，容器实际发布的端口也能识别（去重后合并线索）。
func TestPortSuggestions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), `name: shop
services:
  web:
    image: nginx:1
    ports:
      - "8080:80"
  admin:
    image: admin:1
    ports:
      - "127.0.0.1:8081:80"
`)
	db := adoptTestDB(t)
	rec := model.ComposeProject{Name: "shop", Dir: dir}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	// 8080 已有网站指向；8081 没有
	if err := db.Create(&model.Site{Domain: "shop.example.com", Type: "proxy", Upstream: "127.0.0.1:8080"}).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(nil, db, nil, nil)
	svc.SetContainerPortProvider(func() ([]ContainerPort, error) {
		return []ContainerPort{
			{Project: "shop", Dir: dir, Name: "/shop-web-1", Public: 8080, Private: 80},
			{Project: "shop", Dir: dir, Name: "/shop-admin-1", Public: 8081, Private: 80},
			{Project: "shop", Dir: dir, Name: "/shop-admin-1", Public: 8081, Private: 80},      // 双栈重复上报
			{Project: "other", Dir: "/opt/other", Name: "/other-1", Public: 9999, Private: 80}, // 别的应用
		}, nil
	})
	sugs, err := svc.PortSuggestions(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sugs) != 2 {
		t.Fatalf("应只有本项目两个端口，got %+v", sugs)
	}
	if sugs[0].HostPort != "8081" || sugs[0].SiteCount != 0 || !sugs[0].Running || sugs[0].Service != "admin" {
		t.Fatalf("未绑定网站的端口应排在最前且线索合并完整: %+v", sugs[0])
	}
	if sugs[1].HostPort != "8080" || sugs[1].SiteCount != 1 || sugs[1].Service != "web" {
		t.Fatalf("已绑定端口应排在后面并带站点数: %+v", sugs[1])
	}
}
