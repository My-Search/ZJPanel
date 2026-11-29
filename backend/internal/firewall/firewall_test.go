package firewall

import (
	"strings"
	"testing"
)

func TestGenerateOverlayDropsPort(t *testing.T) {
	p := Policy{Mode: ModeOverlay}
	rules := []Rule{{ID: 7, Direction: DirInput, Action: ActionDrop, Proto: "tcp/udp", PortLo: 8080, Enabled: true}}
	script, hash, err := Generate(p, rules, Options{PanelPort: 9000, SSHPorts: []int{2222}})
	if err != nil {
		t.Fatal(err)
	}
	if hash == "" {
		t.Fatal("hash 为空")
	}
	for _, want := range []string{
		"policy accept;",
		"tcp dport { 2222, 9000 } accept",
		"tcp dport 8080 drop comment \"zjpanel:7\"",
		"udp dport 8080 drop comment \"zjpanel:7\"",
		"chain forward",
		"ct status dnat ct original proto-dst 8080 drop",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("脚本缺少 %q:\n%s", want, script)
		}
	}
}

func TestGenerateManagedAllowAndDefaultDrop(t *testing.T) {
	p := Policy{Mode: ModeManaged, DefaultInput: ActionDrop}
	rules := []Rule{
		{ID: 1, Direction: DirInput, Action: ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true},
		{ID: 2, Direction: DirInput, Action: ActionAccept, Proto: "tcp", PortLo: 443, Enabled: true, Source: "203.0.113.0/24"},
	}
	script, _, err := Generate(p, rules, Options{PanelPort: 9000, SSHPorts: []int{22}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "policy drop;") {
		t.Fatalf("托管模式应默认拒绝:\n%s", script)
	}
	if !strings.Contains(script, "ip saddr 203.0.113.0/24 tcp dport 443 accept") {
		t.Fatalf("缺少来源限制的放行规则:\n%s", script)
	}
}

func TestOverlayRejectsAccept(t *testing.T) {
	_, _, err := Generate(Policy{Mode: ModeOverlay}, []Rule{
		{ID: 1, Direction: DirInput, Action: ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true},
	}, Options{})
	if err == nil || !strings.Contains(err.Error(), "叠加模式") {
		t.Fatalf("应拒绝叠加模式放行，实际: %v", err)
	}
}

func TestValidateRejectsBadInput(t *testing.T) {
	cases := []Rule{
		{Direction: DirInput, Action: ActionDrop, Proto: "tcp", PortLo: 70000, Enabled: true},
		{Direction: DirInput, Action: ActionDrop, Proto: "tcp", PortLo: 900, PortHi: 800, Enabled: true},
		{Direction: DirInput, Action: ActionDrop, Proto: "icmp", Enabled: true},
		{Direction: DirInput, Action: ActionDrop, Proto: "tcp", Source: "2001:db8::1", Enabled: true},
		{Direction: DirForward, Action: ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true},
	}
	for _, r := range cases {
		if _, _, err := Generate(Policy{Mode: ModeManaged, DefaultInput: ActionDrop}, []Rule{r}, Options{}); err == nil {
			t.Fatalf("规则应被拒绝: %+v", r)
		}
	}
}

func TestGenerateKeepsBans(t *testing.T) {
	script, _, err := Generate(Policy{Mode: ModeOverlay}, nil, Options{
		PanelPort: 9000,
		Bans: []Ban{
			{IP: "203.0.113.9", RemainingSeconds: 120},
			{IP: "not-an-ip", RemainingSeconds: 60},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "203.0.113.9 timeout 120s") {
		t.Fatalf("应保留动态封禁:\n%s", script)
	}
	if strings.Contains(script, "not-an-ip") {
		t.Fatalf("非法封禁项不应写入脚本:\n%s", script)
	}
}

func TestGenerateStableHash(t *testing.T) {
	p := Policy{Mode: ModeManaged, DefaultInput: ActionDrop}
	rules := []Rule{{ID: 2, Direction: DirInput, Action: ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true}}
	_, h1, err := Generate(p, rules, Options{PanelPort: 9000, SSHPorts: []int{22}})
	if err != nil {
		t.Fatal(err)
	}
	_, h2, err := Generate(p, rules, Options{PanelPort: 9000, SSHPorts: []int{22}})
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("哈希不稳定: %s != %s", h1, h2)
	}
}

func TestDisabledRuleSkipped(t *testing.T) {
	script, _, err := Generate(Policy{Mode: ModeManaged, DefaultInput: ActionDrop}, []Rule{
		{ID: 1, Direction: DirInput, Action: ActionDrop, Proto: "tcp", PortLo: 3306, Enabled: false},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "3306") {
		t.Fatalf("停用规则不应生成:\n%s", script)
	}
}

func TestNormalizeSourceCIDR(t *testing.T) {
	r := NormalizeRule(Rule{Source: "192.168.1.5/24"})
	if r.Source != "192.168.1.0/24" {
		t.Fatalf("带主机位的 CIDR 应归一为网络地址，实际 %q", r.Source)
	}
	r = NormalizeRule(Rule{Source: "203.0.113.9"})
	if r.Source != "203.0.113.9/32" {
		t.Fatalf("单个 IP 应补 /32，实际 %q", r.Source)
	}
}

func TestPrivateSourcesAllowedBeforeStaticDeny(t *testing.T) {
	p := Policy{Mode: ModeManaged, DefaultInput: ActionDrop}
	rules := []Rule{{ID: 9, Direction: DirInput, Action: ActionDrop, Proto: "tcp", PortLo: 3306, Enabled: true}}
	script, _, err := Generate(p, rules, Options{PanelPort: 9000, SSHPorts: []int{22}})
	if err != nil {
		t.Fatal(err)
	}
	priv := "ip saddr { 10.0.0.0/8, 100.64.0.0/10, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16 } accept"
	if strings.Count(script, priv) != 2 {
		t.Fatalf("INPUT/FORWARD 都应注入私网放行:\n%s", script)
	}
	if strings.Index(script, priv) > strings.Index(script, "tcp dport 3306 drop") {
		t.Fatalf("私网放行必须排在静态封禁之前:\n%s", script)
	}
	if !strings.Contains(script, "ip6 saddr { fc00::/7, fe80::/10 } accept") {
		t.Fatalf("应同时放行 IPv6 内网来源:\n%s", script)
	}
}

func TestPrivateSourcesAlwaysAllowed(t *testing.T) {
	// 内网放行是结构性行为：托管默认拒绝也不能把它封掉，且不依赖任何策略字段。
	for _, mode := range []string{ModeManaged, ModeOverlay} {
		script, _, err := Generate(Policy{Mode: mode, DefaultInput: ActionDrop}, nil, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(script, "172.16.0.0/12") {
			t.Fatalf("%s 模式也应注入私网放行:\n%s", mode, script)
		}
	}
}
