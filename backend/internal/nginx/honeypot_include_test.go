package nginx

import (
	"strings"
	"testing"
)

func TestEnsureHoneypotIncludeIdempotentAndPanelExcluded(t *testing.T) {
	business := `server {
    listen 80;
    server_name a.example.com;
    include /etc/nginx/zjp-security/server.inc;
}
`
	out := EnsureHoneypotInclude(business, "/etc/nginx")
	if strings.Count(out, HoneypotIncludeRel) != 1 {
		t.Fatalf("业务站点应注入一次蜜罐 include:\n%s", out)
	}
	if again := EnsureHoneypotInclude(out, "/etc/nginx"); again != out {
		t.Fatalf("重复注入应幂等:\n%s\n---\n%s", out, again)
	}
	if stripped := RemoveHoneypotInclude(out, "/etc/nginx"); strings.Contains(stripped, HoneypotIncludeRel) {
		t.Fatalf("关闭后应移除 include:\n%s", stripped)
	}
	if again := RemoveHoneypotInclude(business, "/etc/nginx"); again != business {
		t.Fatalf("未注入时移除不应改动配置:\n%s", again)
	}
	panel := `server {
    listen 80;
    server_name panel.example.com;
    include /etc/nginx/zjp-security/server-panel.inc;
}
`
	if got := EnsureHoneypotInclude(panel, "/etc/nginx"); strings.Contains(got, HoneypotIncludeRel) {
		t.Fatalf("管理面不应注入蜜罐 include:\n%s", got)
	}
	converted := EnsurePanelSecurityInclude(out, "/etc/nginx")
	if strings.Contains(converted, HoneypotIncludeRel) || !strings.Contains(converted, PanelSecurityIncludeRel) {
		t.Fatalf("管理面转换应移除蜜罐 include:\n%s", converted)
	}
}
