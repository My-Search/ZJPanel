// 主动防御和人工封禁共用的地址保护。
package main

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"
)

// ---- 白名单保护（封禁动作统一校验，防止误封回环/面板/内网/白名单地址） ----

// ipProtected 判断 IP 是否受保护不可封禁。
func ipProtected(ipStr string, pol defensePolicy) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false // 非法地址不归白名单管，由调用方的校验拒绝
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	if !pol.BanPrivate && ip.IsPrivate() {
		return true
	}
	for _, cidr := range protectedCIDRs(pol) {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// protectedCIDRs 构建受保护网段：策略白名单 + 面板地址（反向通道对端，封了会断 SSH 终端与审计）。
func protectedCIDRs(pol defensePolicy) []net.IPNet {
	out := parseWhitelist(pol.Whitelist)
	for _, e := range pol.Exceptions {
		if time.Now().Before(e.Until) {
			out = append(out, parseWhitelist([]string{e.IP})...)
		}
	}
	out = append(out, panelIPs()...)
	return out
}

func parseWhitelist(list []string) []net.IPNet {
	out := []net.IPNet{}
	for _, w := range list {
		if _, cidr, err := net.ParseCIDR(w); err == nil {
			out = append(out, *cidr)
			continue
		}
		if ip := net.ParseIP(w); ip != nil {
			out = append(out, singleIPNet(ip))
		}
	}
	return out
}

func singleIPNet(ip net.IP) net.IPNet {
	if ip4 := ip.To4(); ip4 != nil {
		return net.IPNet{IP: ip4, Mask: net.CIDRMask(32, 32)}
	}
	return net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}
}

var (
	panelMu        sync.Mutex
	panelCIDRs     []net.IPNet
	panelCachedFor string // 缓存对应的面板地址（地址变更立即失效，避免改配置后仍用旧解析）
	panelResolved  time.Time
)

// panelIPs 把面板地址解析为网段（IP 字面量直接用；域名解析缓存 10 分钟）。
func panelIPs() []net.IPNet {
	panelMu.Lock()
	defer panelMu.Unlock()
	panel := currentPanelAddr()
	if panel == "" {
		return nil
	}
	if panelCachedFor == panel && time.Since(panelResolved) < 10*time.Minute {
		return panelCIDRs
	}
	panelCIDRs = resolveHostNets(panelHost(panel))
	panelCachedFor = panel
	panelResolved = time.Now() // 失败也计时，避免爆破场景下高频 DNS
	return panelCIDRs
}

// currentPanelAddr 取面板地址（测试与运行共用入口；client 未就绪时读配置文件）。
var panelAddrFn = func() string {
	return loadConfig().Panel
}

func currentPanelAddr() string { return panelAddrFn() }

// panelHost 从面板地址剥出主机名/IP（兼容 http(s)://、host:port、裸域名）。
func panelHost(panel string) string {
	h := panel
	if i := strings.Index(h, "://"); i >= 0 {
		h = h[i+3:]
	}
	if i := strings.IndexAny(h, "/?#"); i >= 0 {
		h = h[:i]
	}
	if hp, _, err := net.SplitHostPort(h); err == nil {
		h = hp
	}
	return strings.Trim(h, "[]")
}

func resolveHostNets(host string) []net.IPNet {
	if host == "" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		return []net.IPNet{singleIPNet(ip)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return nil
	}
	out := []net.IPNet{}
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil {
			out = append(out, singleIPNet(ip))
		}
	}
	return out
}
