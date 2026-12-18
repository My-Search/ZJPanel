package site

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/pkg"
)

func writeSiteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPlanCatchAllWhenMissing(t *testing.T) {
	cfg := &pkg.Config{NginxPrefix: t.TempDir()}
	conf, changed := PlanCatchAll(cfg)
	if !changed {
		t.Fatal("缺少 default.conf 时应生成拦截配置")
	}
	for _, want := range []string{
		catchAllMarker,
		"listen 80 default_server;",
		"listen [::]:80 default_server;",
		"return 444;",
		"listen 443 ssl default_server;",
		"listen [::]:443 ssl default_server;",
		"ssl_reject_handshake on;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("拦截配置缺少 %q:\n%s", want, conf)
		}
	}
}

func TestPlanCatchAllReplacesLegacyAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "conf.d", "default.conf")
	legacy := legacyDefaultConfMarker + `
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;
    root /usr/share/nginx/html;
    index index.html;
}
`
	writeSiteFile(t, target, legacy)

	cfg := &pkg.Config{NginxPrefix: dir}
	conf, changed := PlanCatchAll(cfg)
	if !changed {
		t.Fatal("旧版默认首页配置应被替换为拦截配置")
	}
	if strings.Contains(conf, "root /usr/share/nginx/html") {
		t.Fatalf("旧版欢迎页配置未被移除:\n%s", conf)
	}

	writeSiteFile(t, target, conf)
	if _, again := PlanCatchAll(cfg); again {
		t.Fatal("已是拦截配置时不应重复改写")
	}
}

func TestPlanCatchAllSkipsUserDefaultConf(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "conf.d", "default.conf")
	custom := "# my own default site\nserver {\n    listen 80 default_server;\n    server_name _;\n}\n"
	writeSiteFile(t, target, custom)

	if _, changed := PlanCatchAll(&pkg.Config{NginxPrefix: dir}); changed {
		t.Fatal("用户自定义的 default.conf 不应被覆盖")
	}
	b, _ := os.ReadFile(target)
	if string(b) != custom {
		t.Fatalf("自定义 default.conf 被改动了:\n%s", b)
	}
}

func TestPlanCatchAllYieldsClaimedPorts(t *testing.T) {
	dir := t.TempDir()
	enabled := filepath.Join(dir, "sites-enabled")
	// 手工站点声明了 443 default_server：只让出 443，80 仍要拦截。
	writeSiteFile(t, filepath.Join(enabled, "custom.conf"),
		"server {\n    listen 443 ssl default_server;\n    server_name _;\n}\n")

	cfg := &pkg.Config{NginxPrefix: dir}
	conf, changed := PlanCatchAll(cfg)
	if !changed {
		t.Fatal("80 端口空闲时应生成 HTTP 拦截块")
	}
	if !strings.Contains(conf, "listen 80 default_server;") {
		t.Errorf("应保留 80 拦截块:\n%s", conf)
	}
	if strings.Contains(conf, "listen 443 ssl default_server;") {
		t.Errorf("443 已被占用，不应再声明 default_server:\n%s", conf)
	}

	// 80/443 都被占用且还没有 default.conf：不创建空文件。
	writeSiteFile(t, filepath.Join(enabled, "custom80.conf"),
		"server {\n    listen 80 default_server;\n    server_name _;\n}\n")
	if _, changed := PlanCatchAll(cfg); changed {
		t.Fatal("两个端口均被占用时不应改写")
	}
}

// 仓库里随镜像分发的默认配置必须与运行时生成的内容逐字节一致，
// 否则新装容器首启会因尾差被面板判成「需要改写」而多一次无谓的 reload。
func TestDeployDefaultConfMatchesGenerated(t *testing.T) {
	p := filepath.Join("..", "..", "..", "deploy", "nginx-defaults", "conf.d", "default.conf")
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("非仓库源码树环境（镜像内构建后端），跳过")
		}
		t.Fatal(err)
	}
	want := GenerateCatchAllConf(true, true)
	if string(b) != want {
		t.Fatalf("deploy/nginx-defaults/conf.d/default.conf 与 GenerateCatchAllConf 不一致:\n--- deploy ---\n%q\n--- generated ---\n%q", string(b), want)
	}
}
