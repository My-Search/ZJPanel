package pkg

import (
	"net/netip"
	"strings"
)

// CloudflareCIDRs Cloudflare 边缘节点回源网段（官方 https://www.cloudflare.com/ips-v4 / ips-v6）。
// 用途：
//  1. 默认写入 nginx set_real_ip_from，配合 CF-Connecting-IP 把日志/geo/limit_req 还原到真实客户端；
//  2. 自动封禁的兜底保护——即使 realip 未生效，也绝不把 CF 节点地址写进封禁列表（会切断全部 CF 站点）。
//
// CF 调整网段时需同步这里；用户也可在「封禁下发」里追加自己的 CDN/反代网段。
var CloudflareCIDRs = []string{
	// IPv4
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
	// IPv6
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
}

var cloudflarePrefixes = func() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(CloudflareCIDRs))
	for _, c := range CloudflareCIDRs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}()

// IsCloudflareIP 判断地址是否属于 Cloudflare 边缘网段。
// 入参只接受裸 IP（日志里的 $remote_addr），带 CIDR 的地址返回 false。
func IsCloudflareIP(ip string) bool {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range cloudflarePrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
