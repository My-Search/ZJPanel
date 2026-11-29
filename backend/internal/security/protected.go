package security

import (
	"net/netip"
	"strings"

	"zjpanel/backend/internal/pkg"
)

// protectedSet 自动封禁的免封网段：CDN/反代节点地址本身绝不能进封禁列表。
//
// 典型事故：站点在 Cloudflare 后面但 realip 未生效时，nginx 日志里的来源是 CF 边缘 IP；
// WAF 自动封禁会把这些 IP 写进 geo 规则，下一次 reload 后所有走 CF 的站点一起 444。
// 这里把内置 CF 网段和用户配置的「真实 IP 可信网段」统一保护起来（人工封禁仍可显式操作）。
type protectedSet struct {
	prefixes []netip.Prefix
}

func buildProtected(extra []string) *protectedSet {
	set := &protectedSet{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if p, err := netip.ParsePrefix(v); err == nil {
			set.prefixes = append(set.prefixes, p.Masked())
			return
		}
		if a, err := netip.ParseAddr(v); err == nil {
			a = a.Unmap()
			set.prefixes = append(set.prefixes, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	for _, v := range pkg.CloudflareCIDRs {
		add(v)
	}
	for _, v := range extra {
		add(v)
	}
	return set
}

// setProtected 重建免封网段（策略加载/保存时调用）。读侧无锁，自动封禁热路径不抢策略锁。
func (s *Service) setProtected(extra []string) {
	s.protected.Store(buildProtected(extra))
}

// isProtectedProxy 判断地址是否属于 CDN/反代节点网段。
func (s *Service) isProtectedProxy(ip string) bool {
	set := s.protected.Load()
	if set == nil {
		return pkg.IsCloudflareIP(ip)
	}
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range set.prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
