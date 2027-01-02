package honeypot

import (
	"net/netip"
	"time"

	"zjpanel/backend/internal/agentproto"
)

// DecoyPattern 业务站点 Nginx 注入的诱饵路径与 HTTP 监听器共用的唯一匹配口径。
const DecoyPattern = `\.(?:env(?:\..*)?|git/(?:config|HEAD|index)|svn/entries|aws/credentials)|wp-login\.php|wp-admin(?:/.*)?|xmlrpc\.php|phpmyadmin(?:/.*)?|pma(?:/.*)?|adminer\.php|shell\.php|cmd\.php|webshell\.php|manager/html|actuator(?:/.*)?|server-status|backup\.(?:zip|sql|tar\.gz)|db\.sql|config\.php\.bak|old-admin(?:/.*)?|debug/vars`

// Protected 判断来源是否属于永不自动封禁的保护对象（回环、链路本地、私网、白名单、临时免封）。
func Protected(rawIP string, whitelist []string, banPrivate bool, exceptions []agentproto.Exception, now time.Time) bool {
	a, err := netip.ParseAddr(rawIP)
	if err != nil {
		return true
	}
	if a.Zone() != "" {
		a = a.WithZone("")
	}
	if a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsUnspecified() {
		return true
	}
	if !banPrivate && a.IsPrivate() {
		return true
	}
	for _, w := range whitelist {
		if entryMatches(w, a) {
			return true
		}
	}
	for _, ex := range exceptions {
		if ex.Until.After(now) && entryMatches(ex.IP, a) {
			return true
		}
	}
	return false
}

func entryMatches(entry string, a netip.Addr) bool {
	if p, err := netip.ParsePrefix(entry); err == nil {
		return p.Contains(a)
	}
	if ip, err := netip.ParseAddr(entry); err == nil {
		return ip == a
	}
	return false
}
