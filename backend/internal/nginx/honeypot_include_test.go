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
	out := EnsureHoneypotInclude(business, "/etc/nginx", true)
	if strings.Count(out, HoneypotIncludeRel) != 1 {
		t.Fatalf("业务站点应注入一次蜜罐 include:\n%s", out)
	}
	if again := EnsureHoneypotInclude(out, "/etc/nginx", true); again != out {
		t.Fatalf("重复注入应幂等:\n%s\n---\n%s", out, again)
	}
	disabled := EnsureHoneypotInclude(out, "/etc/nginx", false)
	if strings.Contains(disabled, HoneypotIncludeRel) {
		t.Fatalf("停用时应移除 include:\n%s", disabled)
	}
	panel := `server {
    listen 80;
    server_name panel.example.com;
    include /etc/nginx/zjp-security/server-panel.inc;
}
`
	if got := EnsureHoneypotInclude(panel, "/etc/nginx", true); strings.Contains(got, HoneypotIncludeRel) {
		t.Fatalf("管理面不应注入蜜罐 include:\n%s", got)
	}
	converted := EnsurePanelSecurityInclude(out, "/etc/nginx")
	if strings.Contains(converted, HoneypotIncludeRel) || !strings.Contains(converted, PanelSecurityIncludeRel) {
		t.Fatalf("管理面转换应移除蜜罐 include:\n%s", converted)
	}
}
