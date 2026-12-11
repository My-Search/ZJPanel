package httpapi

import (
	"testing"

	"zjpanel/backend/internal/i18n"
)

func TestAuditActionLabel(t *testing.T) {
	cases := []struct{ action, want string }{
		{"auth.login", "登录面板"},
		{"host.check.ssh", "SSH 基线检查"},
		{"host.ban.203.0.113.9", "封禁主机 203.0.113.9"},
		{"security.block.country", "封禁国家"},
		{"custom.unknown.action", "custom.unknown.action"},
		{"", ""},
	}
	for _, c := range cases {
		if got := auditActionLabel(i18n.ZH, c.action); got != c.want {
			t.Errorf("auditActionLabel(%q)=%q, want %q", c.action, got, c.want)
		}
	}
}
