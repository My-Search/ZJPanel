package edgewaf

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"zjpanel/backend/internal/wafdetect"
)

func actionRank(action string) int {
	switch action {
	case "log":
		return 1
	case "challenge":
		return 2
	case "captcha":
		return 3
	case "deny":
		return 4
	}
	return 0
}

// Nginx 的 $uri 可能经业务 rewrite 修改，因此差异检查需要显式开启。只验证原始编码层，
// 不能把合法编码的百分号当成第二条坏转义。对比只决定策略，不重写回源字节。
func ambiguity(q Request, invalidForm bool) string {
	if q.BodySkipped {
		return "unreadable"
	}
	path, query, _ := strings.Cut(q.URI, "?")
	if invalidForm || !validEncoding(path) || !validEncoding(query) {
		return "encoding"
	}
	if !strings.HasPrefix(path, "/") || strings.Contains(q.Path, `\`) || q.Path != wafdetect.LogPath(q.URI) {
		return "normalization"
	}
	return ""
}

func validEncoding(raw string) bool {
	decoded, err := url.PathUnescape(raw)
	return err == nil && utf8.ValidString(decoded) && !strings.ContainsRune(decoded, '\x00')
}
