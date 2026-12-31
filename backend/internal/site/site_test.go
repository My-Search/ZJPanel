package site

import (
	"net"
	"strings"
	"testing"

	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

func TestRenderMaintenanceEscapesXSS(t *testing.T) {
	cfg := &pkg.Config{DataDir: t.TempDir()}
	out := RenderMaintenance(cfg, "", `<script>alert(1)</script>`, `<img src=x onerror=alert(2)>`)
	// 维护页本身带语言协商用的 <script>，所以只按载荷原文判断是否被转义：
	// 原始载荷一个都不许出现，转义后的形态必须出现。
	for _, payload := range []string{`<script>alert(1)</script>`, `<img src=x onerror=alert(2)>`} {
		if strings.Contains(out, payload) {
			t.Fatalf("维护页未转义载荷 %q: %s", payload, out)
		}
	}
	if !strings.Contains(out, "&lt;script&gt;") || !strings.Contains(out, "&lt;img ") {
		t.Fatalf("维护页转义结果不符合预期: %s", out)
	}
}

func TestValidateSiteInputs(t *testing.T) {
	if err := ValidateDomain("panel.example.com"); err != nil {
		t.Errorf("合法域名应通过: %v", err)
	}
	for _, bad := range []string{"", "localhost", "../etc/passwd", "a.com; root /;", "a.com\n}", ".a.com", "-a.com"} {
		if err := ValidateDomain(bad); err == nil {
			t.Errorf("非法域名应被拒绝: %q", bad)
		}
	}

	if err := ValidateUpstream("127.0.0.1:8080"); err != nil {
		t.Errorf("合法反代目标应通过: %v", err)
	}
	if err := ValidateUpstream("[::1]:8080/api"); err != nil {
		t.Errorf("合法 IPv6 反代目标应通过: %v", err)
	}
	for _, bad := range []string{"", "127.0.0.1:8080; root /;", "127.0.0.1:8080\n}", "http://127.0.0.1/../a"} {
		if err := ValidateUpstream(bad); err == nil {
			t.Errorf("非法反代目标应被拒绝: %q", bad)
		}
	}

	if err := ValidateRoot("/usr/share/nginx/html/site1"); err != nil {
		t.Errorf("合法静态目录应通过: %v", err)
	}
	for _, bad := range []string{"/var/www; autoindex on", "/var/www\n}", "/var/www/../etc", "/var/$host"} {
		if err := ValidateRoot(bad); err == nil {
			t.Errorf("非法静态目录应被拒绝: %q", bad)
		}
	}
}

// 反代到面板自身的站点必须关掉请求/响应缓冲：否则 nginx 会把整个上传请求体
// 先落到 client_body_temp_path（容器可写层 = 宿主机磁盘），大文件传输白占空间；
// 全局 client_max_body_size 512m 还会把大文件截成 413。
func TestPanelUpstreamDisablesBuffering(t *testing.T) {
	s := &Service{cfg: &pkg.Config{Port: 9000, NginxLogsDir: "/var/log/nginx"}}

	for _, upstream := range []string{"127.0.0.1:9000", "[::1]:9000", "127.0.0.1:9000/api", "localhost:9000"} {
		conf := s.GenerateProxyConf("panel.example.com", upstream, true, "/c.pem", "/k.pem")
		for _, want := range []string{"proxy_request_buffering off;", "proxy_buffering off;", "client_max_body_size 0;"} {
			if !strings.Contains(conf, want) {
				t.Errorf("面板反代站点 %s 缺少 %q", upstream, want)
			}
		}
	}

	// 普通业务站点保持默认缓冲与 512m 上限，不因为面板的特例被放开。
	for _, upstream := range []string{"127.0.0.1:8081", "10.0.0.5:9000", "app.internal:3000"} {
		conf := s.GenerateProxyConf("blog.example.com", upstream, false, "", "")
		if strings.Contains(conf, "proxy_request_buffering") || strings.Contains(conf, "client_max_body_size") {
			t.Errorf("普通站点 %s 不应注入面板流式指令", upstream)
		}
	}
}

func TestIsPanelUpstream(t *testing.T) {
	s := &Service{cfg: &pkg.Config{Port: 9000}}
	yes := []string{"127.0.0.1:9000", "127.0.0.1:9000/api", "[::1]:9000", "localhost:9000"}
	for _, u := range yes {
		if !s.isPanelUpstream(u) {
			t.Errorf("%q 应识别为面板自身", u)
		}
	}
	no := []string{"127.0.0.1:9001", "10.0.0.5:9000", "127.0.0.1", "", "example.com:9000"}
	for _, u := range no {
		if s.isPanelUpstream(u) {
			t.Errorf("%q 不应识别为面板自身", u)
		}
	}
	// 容器 host 网络下反代常写本机网卡网关地址（如 172.17.0.1），不能只认回环。
	addrs, err := net.InterfaceAddrs()
	if err == nil {
		for _, a := range addrs {
			ip, _, e := net.ParseCIDR(a.String())
			if e == nil && ip.To4() != nil && !ip.IsLoopback() {
				if !IsPanelUpstream(ip.String()+":9000", 9000) {
					t.Errorf("本机网卡地址 %s 应识别为面板自身", ip)
				}
				break
			}
		}
	}
}

func TestPanelSiteUsesPanelSecurityInclude(t *testing.T) {
	s := &Service{cfg: &pkg.Config{Port: 9000, NginxPrefix: "/etc/nginx"}}
	conf := s.ensureSecurityInclude(s.GenerateProxyConf("panel.example.com", "172.17.0.1:9000", true, "/c.pem", "/k.pem"), true)
	if !strings.Contains(conf, nginx.PanelSecurityIncludeRel) || strings.Contains(conf, nginx.SecurityIncludeRel) {
		t.Fatalf("面板站点应使用不含 Edge WAF 的安全片段:\n%s", conf)
	}
	business := s.ensureSecurityInclude(s.GenerateProxyConf("app.example.com", "172.17.0.1:3000", false, "", ""), false)
	if !strings.Contains(business, nginx.SecurityIncludeRel) {
		t.Fatalf("普通业务站点仍应使用完整安全片段:\n%s", business)
	}
}
