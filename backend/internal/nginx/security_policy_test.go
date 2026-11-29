package nginx

import (
	"strings"
	"testing"
)

func TestEnsureSecurityIncludeCoversAllServerBlocks(t *testing.T) {
	// 模拟高级模式手写 conf：HTTPS server 已有 include，HTTP server 没有。
	content := `server {
    listen 80;
    server_name a.example.com;
    location / { return 404; }
}

server {
    listen 443 ssl;
    server_name a.example.com;
    include /etc/nginx/zjp-security/server.inc;
}
`
	out := EnsureSecurityInclude(content, "/etc/nginx")
	if got := strings.Count(out, SecurityIncludeRel); got != 2 {
		t.Fatalf("两个 server 块都应带安全 include，实际 %d 次:\n%s", got, out)
	}

	// 幂等：重复调用不能再插入
	again := EnsureSecurityInclude(out, "/etc/nginx")
	if again != out {
		t.Fatalf("重复调用不应改动配置:\n第一次:\n%s\n第二次:\n%s", out, again)
	}

	// 两个块都没有时各插一行
	plain := "server {\n    server_name b.example.com;\n}\nserver {\n    server_name b.example.com;\n}\n"
	got := EnsureSecurityInclude(plain, "/etc/nginx")
	if n := strings.Count(got, SecurityIncludeRel); n != 2 {
		t.Fatalf("应插入 2 行 include，实际 %d:\n%s", n, got)
	}
}

func TestEnsureSecurityIncludeIgnoresSimilarDirectives(t *testing.T) {
	// 行首的 server_names_hash_bucket_size / 注释里的 server_name 不应被当成锚点
	content := `http {
    server_names_hash_bucket_size 64;
    # server_name should not be a target
}

server {
    listen 80;
    server_name c.example.com;
}
`
	out := EnsureSecurityInclude(content, "/etc/nginx")
	if n := strings.Count(out, SecurityIncludeRel); n != 1 {
		t.Fatalf("只应在真正的 server_name 后插入 1 行，实际 %d:\n%s", n, out)
	}
	if strings.Index(out, SecurityIncludeRel) < strings.Index(out, "server_name c.example.com") {
		t.Fatalf("include 应插在 server_name 之后:\n%s", out)
	}
}
