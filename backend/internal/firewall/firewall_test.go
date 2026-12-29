package firewall

import (
	"strings"
	"testing"
)

func TestGenerateEnabledDefaultDrop(t *testing.T) {
	p := Policy{Enabled: true}
	rules := []Rule{
		{ID: 1, Proto: "tcp", PortSpec: "80", Enabled: true},
		{ID: 2, Proto: "udp", PortSpec: "53", Enabled: true},
	}
	res, err := Generate(p, rules, Options{PanelPort: 9000, IncludePanelPort: true, SSHPorts: []int{2222}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Hash == "" {
		t.Fatal("hash 为空")
	}
	for _, want := range []string{
		"policy drop;",
		"set allow_tcp",
		"set allow_udp",
		"tcp dport @allow_tcp accept",
		"udp dport @allow_udp accept",
		"meta l4proto tcp ct status dnat ct original proto-dst @allow_tcp accept",
		"iifname \"lo\" accept",
		"iifname \"docker0\" accept",
		"iifname \"br-*\" accept",
		"ip saddr @ban_v4 drop",
		"ip6 saddr @ban_v6 drop",
		"ct state established,related accept",
	} {
		if !strings.Contains(res.Script, want) {
			t.Fatalf("脚本缺少 %q:\n%s", want, res.Script)
		}
	}
	for _, p := range []int{22, 80, 2222, 9000} {
		found := false
		for _, x := range res.AllowTCP {
			if x == p {
				found = true
			}
		}
		if !found {
			t.Fatalf("allow_tcp 应包含自动保护端口 %d，实际 %v", p, res.AllowTCP)
		}
	}
}

func TestGenerateDisabledOnlyBans(t *testing.T) {
	res, err := Generate(Policy{Enabled: false}, nil, Options{PanelPort: 9000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Script, "policy accept;") {
		t.Fatalf("停用时应默认放行:\n%s", res.Script)
	}
	for _, want := range []string{"set ban_v4", "set ban_v6", "ip saddr @ban_v4 drop", "ip6 saddr @ban_v6 drop"} {
		if !strings.Contains(res.Script, want) {
			t.Fatalf("停用脚本仍需保留动态封禁 %q:\n%s", want, res.Script)
		}
	}
	if strings.Contains(res.Script, "allow_tcp") {
		t.Fatalf("停用脚本不应生成端口白名单:\n%s", res.Script)
	}
}

func TestForwardChainAlwaysMatchesOriginalDst(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, []Rule{{Proto: "tcp", PortSpec: "80", Enabled: true}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Script, "meta l4proto tcp ct status dnat ct original proto-dst @allow_tcp accept") {
		t.Fatalf("FORWARD 必须按 DNAT 前原始端口匹配:\n%s", res.Script)
	}
	// 旧内核降级路径已移除：FORWARD 里出现裸 tcp dport 就是按容器端口匹配，
	// 会把任意公网端口映射到 80/443 的容器误放出去。
	idx := strings.Index(res.Script, "chain forward {")
	if idx < 0 {
		t.Fatal("缺少 forward 链")
	}
	if strings.Contains(res.Script[idx:], "tcp dport @allow_tcp accept") {
		t.Fatalf("FORWARD 不应再出现按容器端口的放行:\n%s", res.Script[idx:])
	}
}

func TestSourceRuleUsesOriginalDstInForward(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, []Rule{
		{ID: 5, Proto: "tcp", PortSpec: "443", SourceCIDR: "203.0.113.9", Enabled: true},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Script, "ip saddr 203.0.113.9 tcp dport 443 accept") {
		t.Fatalf("INPUT 来源规则应直接匹配:\n%s", res.Script)
	}
	if !strings.Contains(res.Script, "ip saddr 203.0.113.9 meta l4proto tcp ct status dnat ct original proto-dst 443 accept") {
		t.Fatalf("FORWARD 来源规则应按 DNAT 前原始端口匹配:\n%s", res.Script)
	}
}

func TestMultiSourceIPv4IPv6(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, []Rule{{
		ID: 9, Proto: "both", PortSpec: "2096", Enabled: true,
		SourceCIDR: "allow 173.245.48.0/20; 104.16.0.0/13; 2400:cb00::/32;",
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ip saddr { 104.16.0.0/13, 173.245.48.0/20 } tcp dport 2096 accept",
		"ip saddr { 104.16.0.0/13, 173.245.48.0/20 } udp dport 2096 accept",
		"ip6 saddr 2400:cb00::/32 tcp dport 2096 accept",
		"ip6 saddr 2400:cb00::/32 meta l4proto udp ct status dnat ct original proto-dst 2096 accept",
	} {
		if !strings.Contains(res.Script, want) {
			t.Fatalf("多来源规则缺少 %q:\n%s", want, res.Script)
		}
	}
}

func TestSplitSourcesCloudflareList(t *testing.T) {
	const list = `allow 173.245.48.0/20;
allow 103.21.244.0/22;
allow 103.22.200.0/22;
allow 103.31.4.0/22;
allow 141.101.64.0/18;
allow 108.162.192.0/18;
allow 190.93.240.0/20;
allow 188.114.96.0/20;
allow 197.234.240.0/22;
allow 198.41.128.0/17;
allow 162.158.0.0/15;
allow 104.16.0.0/13;
allow 104.24.0.0/14;
allow 172.64.0.0/13;
allow 131.0.72.0/22;
# IPv6
allow 2400:cb00::/32;
allow 2606:4700::/32;
allow 2803:f800::/32;
allow 2405:b500::/32;
allow 2405:8100::/32;
allow 2a06:98c0::/29;
allow 2c0f:f248::/32;`
	src, err := SplitSources(list)
	if err != nil {
		t.Fatal(err)
	}
	if len(src) != 22 {
		t.Fatalf("应解析出 22 个 Cloudflare 网段，实际 %d: %v", len(src), src)
	}
}

func TestAntiSpoofOnlyWithPublicInterface(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, nil, Options{WanInterface: "eth0"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Script, `iifname "eth0" ip saddr {`) {
		t.Fatalf("探测到独占公网网卡时应启用防欺骗:\n%s", res.Script)
	}
	res, err = Generate(Policy{Enabled: true}, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Script, `iifname "eth0" ip saddr {`) {
		t.Fatalf("VPC 共存模式不应按接口封私网源:\n%s", res.Script)
	}
}

func TestValidateRejectsBadInput(t *testing.T) {
	cases := []Rule{
		{Proto: "tcp", PortSpec: "70000", Enabled: true},
		{Proto: "tcp", PortSpec: "900-800", Enabled: true},
		{Proto: "icmp", PortSpec: "80", Enabled: true},
		{Proto: "tcp", PortSpec: "80", SourceCIDR: "not-a-cidr", Enabled: true},
		{Proto: "tcp", PortSpec: "80", SourceCIDR: "2001:db8::1/129", Enabled: true},
		{Proto: "tcp", PortSpec: "", SourceCIDR: "", Enabled: true},
		{Proto: "tcp", PortSpec: "80,443", Enabled: true},
	}
	for _, r := range cases {
		if _, err := Generate(Policy{Enabled: true}, []Rule{r}, Options{}); err == nil {
			t.Fatalf("规则应被拒绝: %+v", r)
		}
	}
}

func TestValidateRejectsCommentOnlySource(t *testing.T) {
	r := Rule{Proto: "tcp", PortSpec: "2096", Enabled: true, SourceCIDR: "# IPv6\nallow"}
	if err := ValidateRule(r); err == nil {
		t.Fatal("只有注释/allow 前缀而无有效地址的来源应被拒绝，不能静默变成所有公网")
	}
}

func TestDisabledRuleSkipped(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, []Rule{
		{ID: 1, Proto: "tcp", PortSpec: "3306", Enabled: false},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Script, "3306") {
		t.Fatalf("停用规则不应生成:\n%s", res.Script)
	}
}

func TestNormalizeSourceCIDR(t *testing.T) {
	r := NormalizeRule(Rule{SourceCIDR: "192.168.1.5/24"})
	if r.SourceCIDR != "192.168.1.0/24" {
		t.Fatalf("带主机位的 CIDR 应归一为网络地址，实际 %q", r.SourceCIDR)
	}
	r = NormalizeRule(Rule{SourceCIDR: "203.0.113.9"})
	if r.SourceCIDR != "203.0.113.9" {
		t.Fatalf("单个 IP 不应补 /32，实际 %q", r.SourceCIDR)
	}
	r = NormalizeRule(Rule{SourceCIDR: "104.16.0.0/13, 172.64.0.0/13\n2400:cb00::/32"})
	if r.SourceCIDR != "104.16.0.0/13, 172.64.0.0/13, 2400:cb00::/32" {
		t.Fatalf("多来源应规范化并按字典序排列，实际 %q", r.SourceCIDR)
	}
	r = NormalizeRule(Rule{Proto: "tcp/udp", PortSpec: " 080 "})
	if r.Proto != ProtoBoth {
		t.Fatalf("tcp/udp 应归一为 both，实际 %q", r.Proto)
	}
	if r.PortSpec != "80" {
		t.Fatalf("端口应归一为 80，实际 %q", r.PortSpec)
	}
}

func TestParsePortSpec(t *testing.T) {
	cases := []struct {
		spec   string
		lo, hi int
		err    bool
	}{
		{"80", 80, 80, false},
		{"8000-8010", 8000, 8010, false},
		{" 443 ", 443, 443, false},
		{"", 0, 0, false},
		{"0", 0, 0, true},
		{"65536", 0, 0, true},
		{"10-9", 0, 0, true},
		{"1-2-3", 0, 0, true},
		{"80,443", 0, 0, true},
	}
	for _, c := range cases {
		lo, hi, err := ParsePortSpec(c.spec)
		if (err != nil) != c.err {
			t.Fatalf("%q 错误期望 %v，实际 %v", c.spec, c.err, err)
		}
		if err == nil && (lo != c.lo || hi != c.hi) {
			t.Fatalf("%q 解析为 %d-%d，期望 %d-%d", c.spec, lo, hi, c.lo, c.hi)
		}
	}
}

func TestPortRangeBecomesSetElement(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, []Rule{
		{Proto: "tcp", PortSpec: "8000-8010", Enabled: true},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Script, "8000-8010") {
		t.Fatalf("端口段应写入 allow_tcp 集合:\n%s", res.Script)
	}
	if len(res.AllowTCP) == 0 || res.AllowTCP[0] != 22 {
		t.Fatalf("单端口列表不应混入端口段，实际 %v", res.AllowTCP)
	}
}

func TestProtectedPortsAlwaysIncludeSSH22(t *testing.T) {
	ports := ProtectedTCPPorts(9000, false, nil)
	if len(ports) != 1 || ports[0] != 22 {
		t.Fatalf("远程模式应只保底 22，实际 %v", ports)
	}
	ports = ProtectedTCPPorts(9000, true, []int{2222, 22})
	if len(ports) != 3 || ports[0] != 22 || ports[1] != 2222 || ports[2] != 9000 {
		t.Fatalf("本机模式应含 22/自定义 SSH/面板端口，实际 %v", ports)
	}
}

func TestProtocolMatchesAndSnapshotUpgrade(t *testing.T) {
	res, err := Generate(Policy{Enabled: true}, []Rule{
		{Proto: ProtoTCP, PortSpec: "80", Enabled: true},
		{Proto: ProtoUDP, PortSpec: "5300-5310", Enabled: true},
		{Proto: ProtoBoth, SourceCIDR: "203.0.113.9, 2001:db8::1", Enabled: true},
	}, Options{SSHPorts: []int{2222}, WanInterface: "eth0"})
	if err != nil {
		t.Fatal(err)
	}
	input, forward, ok := strings.Cut(res.Script, "chain forward {")
	if !ok || !strings.Contains(input, "hook input priority filter; policy drop;") || !strings.Contains(forward, "hook forward priority -5; policy drop;") {
		t.Fatal("INPUT、FORWARD 都必须默认拒绝")
	}
	old := res.Script
	for _, proto := range []string{"tcp", "udp"} {
		portMatch := "ct status dnat ct original proto-dst @allow_" + proto + " accept"
		strict := "meta l4proto " + proto + " " + portMatch
		if strings.Count(forward, "@allow_"+proto) != 1 || !strings.Contains(forward, strict) || !strings.Contains(input, proto+" dport @allow_"+proto+" accept") {
			t.Fatalf("全局 %s 端口集合未限定协议", proto)
		}
		for _, src := range []string{"ip saddr 203.0.113.9", "ip6 saddr 2001:db8::1"} {
			match := src + " meta l4proto " + proto
			if !strings.Contains(input, match+" accept") || !strings.Contains(forward, match+" ct status dnat accept") {
				t.Fatalf("来源全端口规则必须匹配协议：%s", match)
			}
		}
		old = strings.Replace(old, strict, portMatch, 1)
	}
	if ProtocolScoped(old) || !ProtocolScoped(res.Script) {
		t.Fatal("未区分新旧规则")
	}
	for _, script := range []string{old, res.Script} {
		if got, hash := UpgradeProtocolMatches(script); got != res.Script || hash != res.Hash {
			t.Fatal("迁移应幂等且只修改协议匹配，不改变网卡、SSH 端口或其他语义")
		}
	}
}

func TestGenerateStableHash(t *testing.T) {
	p := Policy{Enabled: true}
	rules := []Rule{{ID: 2, Proto: "tcp", PortSpec: "80", Enabled: true}}
	opt := Options{PanelPort: 9000, SSHPorts: []int{22}}
	r1, err := Generate(p, rules, opt)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Generate(p, rules, opt)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Hash != r2.Hash {
		t.Fatalf("哈希不稳定: %s != %s", r1.Hash, r2.Hash)
	}
	r3, err := Generate(p, []Rule{{ID: 2, Proto: "tcp", PortSpec: "80", Enabled: true, Comment: "站点"}}, opt)
	if err != nil {
		t.Fatal(err)
	}
	// 「所有来源」的规则备注不进入自动生成的端口集合脚本，改备注不应造成漂移；
	// 限定来源的规则才逐条生成并携带 comment。
	if r3.Hash != r1.Hash {
		t.Fatal("仅备注变化不应改变结构哈希")
	}
}
