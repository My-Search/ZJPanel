package httpapi

import (
	"strings"

	"zjpanel/backend/internal/i18n"
)

// auditActionLabel 把审计 action（语言中立机器 token）转成当前语言的展示标签。
// 未收录的自定义/新增动作回退原始 token，保证升级后新调用点不会显示空白。
func auditActionLabel(loc i18n.Locale, action string) string {
	action = strings.TrimSpace(action)
	if action == "" {
		return ""
	}
	if v, ok := i18n.Lookup(loc, "audit.action."+action); ok {
		return v
	}
	// 动态 action：固定前缀 + 动作/类型/IP 后缀（docker 容器动作、主机基线检查、
	// 组网隧道开关、MCP 封禁/解封 IP）。
	if base, suffix, ok := splitAuditAction(action); ok {
		if v, ok := i18n.Lookup(loc, "audit.action."+base+"."+suffix); ok {
			return v
		}
		if v, ok := i18n.Lookup(loc, "audit.action."+base); ok {
			if suffix == "" {
				return v
			}
			return v + " " + suffix
		}
	}
	return action
}

func splitAuditAction(action string) (base, suffix string, ok bool) {
	for _, base := range []string{"docker.container", "host.check", "mesh.tunnel", "host.ban", "host.unban"} {
		if strings.HasPrefix(action, base+".") {
			return base, strings.TrimSpace(strings.TrimPrefix(action, base+".")), true
		}
	}
	return "", "", false
}
