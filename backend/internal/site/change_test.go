package site

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

// 子进程只模拟 nginx 的两个命令，能分别在校验、重载阶段注入错误。
func TestMain(m *testing.M) {
	if fail := os.Getenv("ZJPANEL_TEST_NGINX"); fail != "" && len(os.Args) > 1 {
		switch os.Args[1] {
		case "-t", "-s":
			if os.Args[1] == fail {
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func newChangeTest(t *testing.T) (*Service, *model.Site) {
	t.Helper()
	root := t.TempDir()
	cfg := &pkg.Config{DataDir: root, NginxPrefix: root, NginxBin: filepath.Join(root, "no-nginx")}
	ng := nginx.New(cfg)
	for _, dir := range []string{ng.SitesEnabledDir(), ng.SitesAvailableDir()} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(root, "test.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(&model.Site{}, &model.SiteCheckConfig{}, &model.SiteCheckState{}, &model.SiteCheckSample{}, &model.CertInfo{}); err != nil {
		t.Fatal(err)
	}
	s := New(cfg, db, ng)
	st, err := s.Create(SaveReq{Domain: "app.example.test", Type: "proxy", Upstream: "127.0.0.1:8080"})
	if err != nil {
		t.Fatal(err)
	}
	return s, st
}

func TestFailedSiteChangeRestoresFilesAndDB(t *testing.T) {
	for _, op := range []string{"update", "maintenance", "disable", "delete", "advanced", "raw"} {
		t.Run(op, func(t *testing.T) {
			s, st := newChangeTest(t)
			t.Setenv("ZJPANEL_TEST_NGINX", "-t")
			if op == "raw" {
				t.Setenv("ZJPANEL_TEST_NGINX", "-s")
			}
			bin, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			s.cfg.NginxBin = bin
			if op == "advanced" {
				if err := s.db.Model(st).Update("advanced", true).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(s.ng.AvailablePath(st.Domain), []byte("original"), 0644); err != nil {
				t.Fatal(err)
			}
			oldLink, _ := os.Readlink(s.ng.EnabledPath(st.Domain))
			called := false
			s.OnChange = func(*model.Site) { called = true }
			switch op {
			case "update":
				_, err = s.Update(st.ID, SaveReq{Upstream: "127.0.0.1:8081"})
			case "maintenance", "disable":
				err = s.SetState(st.ID, op)
			case "delete":
				err = s.Delete(st.ID)
			case "advanced":
				err = s.SetAdvanced(st.ID, false)
			case "raw":
				err = s.SaveConf(st.ID, "new content")
			}
			if err == nil || called {
				t.Errorf("失败操作不应提交或触发变更: err=%v called=%v", err, called)
			}
			var row model.Site
			if err := s.db.First(&row, st.ID).Error; err != nil || row.Upstream != st.Upstream || row.Maintenance || row.Advanced != st.Advanced {
				t.Errorf("元数据未还原: %+v %v", row, err)
			}
			if b, err := os.ReadFile(s.ng.AvailablePath(st.Domain)); err != nil || string(b) != "original" {
				t.Errorf("配置未还原: %q err=%v", b, err)
			}
			if _, err := os.Stat(s.ng.EnabledPath(st.Domain)); err != nil {
				t.Errorf("启用状态丢失: %v", err)
			}
			if link, _ := os.Readlink(s.ng.EnabledPath(st.Domain)); link != oldLink {
				t.Errorf("链接未还原: %s", link)
			}
			if _, err := os.Stat(s.ng.MaintenancePath(st.Domain)); !os.IsNotExist(err) {
				t.Errorf("残留维护配置 %v", err)
			}
		})
	}
}

func TestSiteCommitFailureRestoresCertificateAndConfig(t *testing.T) {
	s, st := newChangeTest(t)
	if err := os.MkdirAll(s.SSLDir(st.Domain), 0700); err != nil {
		t.Fatal(err)
	}
	cert := model.CertInfo{CertPath: filepath.Join(s.cfg.DataDir, "new.crt"), KeyPath: filepath.Join(s.cfg.DataDir, "new.key")}
	if err := s.db.Create(&cert).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.ng.EnabledPath(st.Domain)); err != nil {
		t.Fatal(err)
	}
	old := map[string]string{s.SSLCertPath(st.Domain): "old cert", s.SSLKeyPath(st.Domain): "old key", s.ng.AvailablePath(st.Domain): "", s.ng.EnabledPath(st.Domain): "enabled copy"}
	for path, text := range old {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{cert.CertPath, cert.KeyPath} {
		if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.Exec(`CREATE TRIGGER reject_update BEFORE UPDATE ON sites BEGIN SELECT RAISE(ABORT, 'test'); END`).Error; err != nil {
		t.Fatal(err)
	}
	s.OnChange = func(*model.Site) { t.Error("提交失败触发了回调") }
	if _, err := s.Update(st.ID, SaveReq{Upstream: "127.0.0.1:8081", SSL: true, SSLCertInfoID: &cert.ID}); err == nil {
		t.Fatal("应返回数据库写入错误")
	}
	for path, want := range old {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s 未还原: %q %v", path, b, err)
		}
	}
}

func TestRefreshPanelSecurityIncludeSwitchesAdvancedConf(t *testing.T) {
	s, _ := newChangeTest(t)
	s.cfg.Port = 9000
	panel, err := s.Create(SaveReq{Domain: "panel.example.test", Type: "proxy", Upstream: "127.0.0.1:9000"})
	if err != nil {
		t.Fatal(err)
	}
	path := s.ng.AvailablePath(panel.Domain)
	legacy := "server {\n    listen 80;\n    server_name panel.example.test;\n" + nginx.SecurityIncludeLine(s.cfg.NginxPrefix) + "\n}\n"
	if err := os.WriteFile(path, []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	changed := s.RefreshPanelSecurityInclude()
	if len(changed) != 1 || changed[0] != panel.Domain {
		t.Fatalf("应刷新面板反代站点: %v", changed)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), nginx.PanelSecurityIncludeRel) || strings.Contains(string(got), nginx.SecurityIncludeRel) {
		t.Fatalf("管理面 conf 应切换到不含 Edge WAF 的 include:\n%s", got)
	}
	if again := s.RefreshPanelSecurityInclude(); len(again) != 0 {
		t.Fatalf("重复刷新不应再改动: %v", again)
	}
}

func TestSiteChangeSuccessfulLifecycle(t *testing.T) {
	s, st := newChangeTest(t)
	calls := 0
	s.OnChange = func(*model.Site) { calls++ }
	if _, err := s.Update(st.ID, SaveReq{Upstream: "127.0.0.1:8081"}); err != nil {
		t.Fatal(err)
	}
	var updated model.Site
	if err := s.db.First(&updated, st.ID).Error; err != nil || updated.Upstream != "127.0.0.1:8081" {
		t.Fatalf("站点更新未持久化: %+v %v", updated, err)
	}
	for _, state := range []string{"disable", "enable", "maintenance", "enable"} {
		if err := s.SetState(st.ID, state); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		_, err := os.Stat(s.ng.EnabledPath(st.Domain))
		if (err == nil) != (state == "enable") {
			t.Fatalf("%s: %v", state, err)
		}
	}
	if err := s.Delete(st.ID); err != nil {
		t.Fatal(err)
	}
	if calls != 6 {
		t.Fatalf("变更回调 %d 次", calls)
	}
}
