package extmcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// 出站安全：第三方 MCP 地址来自用户配置，必须防 SSRF / DNS Rebinding。
// ZJPanel 默认 host 网络，127.0.0.1 直通宿主机（含面板自身 9000 与宿主本地服务），
// 因此「允许私网」是显式开关，默认关闭。

// blockedNets 明确禁止的非公网网段（除 net.IP 自带判定外补齐 CGNAT 等保留段）。
var blockedNets = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4",
		"240.0.0.0/4", "::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}()

// isBlockedIP 判断地址是否属于禁止直连的范围。
func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
		return true
	}
	for _, p := range blockedNets {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// checkHostLiteral 校验 URL 的 host 字面量（不做 DNS 解析，解析在建连时原子校验）。
// 未开启 allowPrivate 时，拒绝 localhost 与私网/回环/保留 IP 字面量。
func checkHostLiteral(host string) error {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return fmt.Errorf("URL 缺少主机名")
	}
	lower := strings.ToLower(h)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("未开启「允许私网」时禁止访问 localhost")
	}
	if ip := net.ParseIP(h); ip != nil {
		if isBlockedIP(ip) {
			return fmt.Errorf("未开启「允许私网」时禁止访问内网/回环地址 %s", h)
		}
	}
	return nil
}

// safeDialer 直连出站：先解析、校验全部候选 IP，再用通过校验的 IP 建连，
// 避免「先解析后建连」的 TOCTOU（DNS Rebinding）。
type safeDialer struct {
	allowPrivate bool
	dialer       net.Dialer
}

func (d *safeDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if !d.allowPrivate && isBlockedIP(ip) {
			return nil, fmt.Errorf("拒绝访问内网/回环地址 %s", host)
		}
	} else {
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("解析域名失败: %w", err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("域名无解析结果: %s", host)
		}
		// 任何一个候选 IP 落在禁区就整体拒绝（防解析结果混杂公网+内网）
		for _, it := range ips {
			if !d.allowPrivate && isBlockedIP(it.IP) {
				return nil, fmt.Errorf("域名 %s 解析到内网/回环地址 %s，已拒绝", host, it.IP)
			}
		}
		var lastErr error
		for _, it := range ips {
			conn, derr := d.dialer.DialContext(ctx, network, net.JoinHostPort(it.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, fmt.Errorf("连接失败: %w", lastErr)
	}
	return d.dialer.DialContext(ctx, network, addr)
}

// redirectPolicy 限制最多 3 跳，禁止跨主机跳转，且跳转目标同样做字面量校验。
func redirectPolicy(allowPrivate bool) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("重定向次数过多")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return errors.New("重定向目标协议非法")
		}
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return errors.New("禁止跨主机重定向")
		}
		if !allowPrivate {
			if err := checkHostLiteral(req.URL.Hostname()); err != nil {
				return err
			}
		}
		return nil
	}
}

// PublicHTTPSClient 让第三方插件复用直连地址校验；不读代理环境变量，不允许重定向或降级。
func PublicHTTPSClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{DialContext: (&safeDialer{}).DialContext, DisableKeepAlives: true},
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// 在发出每个请求前检查宿主策略，覆盖重定向和 SSE 动态提供的 POST 端点。
type scopedTransport struct {
	*http.Transport
	check func(*url.URL) error
}

func (t scopedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.check(r.URL); err != nil {
		return nil, err
	}
	return t.Transport.RoundTrip(r)
}

// newHTTPClient 按 Server 配置构建出站客户端。
// 未配置代理：自定义 DialContext 做原子解析校验；
// 配置代理：目标解析交给代理由（规避境内 DNS 污染/超时），但仍校验目标 host 字面量与跳转。
func newHTTPClient(s Server, timeout time.Duration) (*http.Client, error) {
	transport := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	if strings.TrimSpace(s.Proxy) != "" {
		pu, err := url.Parse(strings.TrimSpace(s.Proxy))
		if err != nil || pu.Host == "" {
			return nil, fmt.Errorf("代理地址非法")
		}
		transport.Proxy = http.ProxyURL(pu)
	} else {
		transport.DialContext = (&safeDialer{allowPrivate: s.AllowPrivate}).DialContext
	}
	if timeout <= 0 {
		timeout = DefaultTimeoutSec * time.Second
	}
	var rt http.RoundTripper = transport
	if s.CheckURL != nil {
		rt = scopedTransport{transport, s.CheckURL}
	}
	return &http.Client{
		Transport:     rt,
		Timeout:       timeout + 10*time.Second, // 兜底；正常由请求 ctx 控制
		CheckRedirect: redirectPolicy(s.AllowPrivate),
	}, nil
}
