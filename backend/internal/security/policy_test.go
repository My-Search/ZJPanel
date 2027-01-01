package security

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/pkg"
)

func TestSetMaskState(t *testing.T) {
	s := &Service{}
	s.SetMaskState(logmap.MaskConfig{
		Mode: logmap.MaskModeBlock, Enforce: true,
		Block: logmap.MaskRule{Countries: []string{"RU"}},
	})
	mode, countries := s.maskSnapshot()
	if mode != logmap.MaskModeBlock || len(countries) != 1 || countries[0] != "RU" {
		t.Fatalf("block 拦截状态错误: mode=%s countries=%v", mode, countries)
	}
	// 开放模式空规则 = 不启用，避免默认拦截全站
	s.SetMaskState(logmap.MaskConfig{Mode: logmap.MaskModeAllow, Enforce: true})
	if mode, _ := s.maskSnapshot(); mode != logmap.MaskModeOff {
		t.Fatalf("空 allow 规则应视为未启用，实际 mode=%s", mode)
	}
	// 未勾选真实拦截时始终 off
	s.SetMaskState(logmap.MaskConfig{
		Mode: logmap.MaskModeBlock, Enforce: false,
		Block: logmap.MaskRule{Countries: []string{"US"}},
	})
	if mode, _ := s.maskSnapshot(); mode != logmap.MaskModeOff {
		t.Fatalf("Enforce=false 应视为未启用，实际 mode=%s", mode)
	}
}

func TestRenderRealIP(t *testing.T) {
	p := &Policy{
		RealIPEnabled: true,
		RealIPHeader:  "CF-Connecting-IP",
		RealIPFrom:    []string{"104.16.0.0/13", "2606:4700::/32"},
	}
	out, warns := renderRealIP(p, true)
	for _, want := range []string{
		"set_real_ip_from 104.16.0.0/13;",
		"set_real_ip_from 2606:4700::/32;",
		"real_ip_header CF-Connecting-IP;",
		"real_ip_recursive on;",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("真实 IP 配置缺少 %q:\n%s", want, out)
		}
	}
	if len(warns) != 0 {
		t.Fatalf("模块可用时不应告警: %v", warns)
	}

	out, warns = renderRealIP(p, false)
	if !strings.Contains(out, "未编译 http_realip_module") {
		t.Fatalf("模块缺失时应输出跳过说明:\n%s", out)
	}
	if len(warns) != 1 {
		t.Fatalf("模块缺失应产生 1 条告警，实际 %v", warns)
	}

	p.RealIPEnabled = false
	out, warns = renderRealIP(p, true)
	if !strings.Contains(out, "已关闭") || len(warns) != 0 {
		t.Fatalf("关闭时不应下发指令或告警: out=%q warns=%v", out, warns)
	}
}

func TestNormalizePolicyRealIPDefaults(t *testing.T) {
	p := &Policy{} // 模拟老版本 policy.json：没有 realIp* 字段
	normalizePolicy(p)
	if !p.RealIPEnabled || p.RealIPHeader != "CF-Connecting-IP" {
		t.Fatalf("老策略应补默认真实 IP 配置: %+v", p)
	}
	if len(p.RealIPFrom) != len(pkg.CloudflareCIDRs) {
		t.Fatalf("应补全 Cloudflare 网段，实际 %d 条", len(p.RealIPFrom))
	}

	// 用户显式清空（非 nil 空切片）时不能反复回填
	p = &Policy{RealIPEnabled: false, RealIPHeader: "X-Forwarded-For", RealIPFrom: []string{}}
	normalizePolicy(p)
	if p.RealIPEnabled || len(p.RealIPFrom) != 0 {
		t.Fatalf("显式关闭/清空应被尊重: %+v", p)
	}
}

func TestValidatePolicyRealIP(t *testing.T) {
	s := &Service{}
	p := defaultPolicy()
	p.RealIPFrom = []string{"0.0.0.0/0"}
	if err := s.validatePolicy(p); err == nil {
		t.Fatal("信任全部地址应被拒绝")
	}

	p = defaultPolicy()
	p.RealIPHeader = "Bad Header"
	if err := s.validatePolicy(p); err == nil {
		t.Fatal("非法请求头应被拒绝")
	}

	p = defaultPolicy()
	p.RealIPEnabled = true
	p.RealIPFrom = nil
	if err := s.validatePolicy(p); err == nil {
		t.Fatal("启用还原但无可信网段应被拒绝")
	}

	if err := s.validatePolicy(defaultPolicy()); err != nil {
		t.Fatalf("默认策略应通过校验: %v", err)
	}
}

func TestSensitivePathIgnoresPanelAPI(t *testing.T) {
	// 面板自身前端轮询的 /api/backup/* 不能被记成敏感路径探测
	if isSensitivePath("/api/backup/list") || isSensitivePath("/api/backup/items") {
		t.Fatal("/api/ 路由不应命中敏感路径")
	}
	// 真正的暴露面仍要命中
	for _, p := range []string{"/backup/db.zip", "/.env", "/wp-admin/", "/.git/config"} {
		if !isSensitivePath(p) {
			t.Fatalf("%q 应命中敏感路径", p)
		}
	}
}

func TestBanAutoRespectsPolicySwitchAndProtectedCDN(t *testing.T) {
	s := &Service{}
	s.pol.Store(&Policy{AutoBan: false})
	n, err := s.BanAuto([]BanRequest{{IP: "203.0.113.9", Minutes: 10}})
	if err != nil || n != 0 || len(s.PolicyCopy().BlockIPs) != 0 {
		t.Fatalf("autoBan 关闭时不应落封禁: n=%d err=%v blocks=%+v", n, err, s.PolicyCopy().BlockIPs)
	}

	s.pol.Store(&Policy{AutoBan: true})
	s.setProtected(nil)
	n, err = s.BanAuto([]BanRequest{{IP: "104.16.1.1", Minutes: 10}}) // Cloudflare 边缘 IP
	if err != nil || n != 0 || len(s.PolicyCopy().BlockIPs) != 0 {
		t.Fatalf("CF 节点地址不能被自动封禁: n=%d err=%v blocks=%+v", n, err, s.PolicyCopy().BlockIPs)
	}
}

func TestProtectedProxyIncludesConfiguredRanges(t *testing.T) {
	s := &Service{}
	s.setProtected([]string{"198.51.100.0/24"})
	if !s.IsProtectedProxy("198.51.100.7") {
		t.Fatal("自定义可信反代网段应受保护")
	}
	if !s.IsProtectedProxy("104.16.1.1") {
		t.Fatal("内置 Cloudflare 网段应受保护")
	}
	if s.IsProtectedProxy("203.0.113.9") {
		t.Fatal("普通客户端地址不应受保护")
	}
}
