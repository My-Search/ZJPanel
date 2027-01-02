package security

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/nginx"
)

func TestHoneypotSnippetPublishesIndependentInclude(t *testing.T) {
	s := localPolicy(t)
	base := s.cfg.NginxPrefix
	dir := filepath.Join(base, "sites-available")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := "server {\n    listen 80;\n    server_name hp.example.com;\n    include " + filepath.ToSlash(filepath.Join(base, nginx.SecurityIncludeRel)) + ";\n}\n"
	confPath := filepath.Join(dir, "hp.example.com.conf")
	if err := os.WriteFile(confPath, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(dir, "plain.example.com.conf")
	plain := "server {\n    listen 80;\n    server_name plain.example.com;\n}\n"
	if err := os.WriteFile(plainPath, []byte(plain), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.applyPolicyOnly(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(plainPath); !strings.Contains(string(b), nginx.SecurityIncludeRel) {
		t.Fatalf("首次发布应为业务站点注入安全 include: %s", b)
	}
	hpFile := filepath.Join(base, nginx.HoneypotIncludeRel)
	if _, err := os.Stat(hpFile); !os.IsNotExist(err) {
		t.Fatalf("蜜罐关闭时不应生成 honeypot.inc: %v", err)
	}
	untouched, _ := os.ReadFile(confPath)
	if strings.Contains(string(untouched), nginx.HoneypotIncludeRel) {
		t.Fatalf("蜜罐关闭时不应注入 include: %s", untouched)
	}

	if err := s.SetHoneypotSnippet("location ~* ^/hp-test$ { return 200; }\n"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(hpFile)
	if err != nil || !strings.Contains(string(b), "hp-test") {
		t.Fatalf("独立 honeypot.inc 未写入: %v %s", err, b)
	}
	site, err := os.ReadFile(confPath)
	if err != nil || !strings.Contains(string(site), nginx.HoneypotIncludeRel) {
		t.Fatalf("业务站点未注入独立 include: %v %s", err, site)
	}

	if err := s.SetHoneypotSnippet(""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hpFile); !os.IsNotExist(err) {
		t.Fatalf("关闭后应删除 honeypot.inc: %v", err)
	}
	site, _ = os.ReadFile(confPath)
	if strings.Contains(string(site), nginx.HoneypotIncludeRel) {
		t.Fatalf("关闭后应从业务站点移除 include: %s", site)
	}
}
