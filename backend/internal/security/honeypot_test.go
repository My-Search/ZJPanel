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
	if err := s.SetHoneypotSnippet("location ~* ^/hp-test$ { return 200; }\n"); err != nil {
		t.Fatal(err)
	}
	hpFile := filepath.Join(base, nginx.HoneypotIncludeRel)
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
	b, _ = os.ReadFile(hpFile)
	if !strings.Contains(string(b), "disabled") {
		t.Fatalf("关闭后应写 disabled 占位: %s", b)
	}
}
