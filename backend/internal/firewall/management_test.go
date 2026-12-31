package firewall

import (
	"slices"
	"strings"
	"testing"
)

func TestManagementScopeAndOrdering(t *testing.T) {
	opt := Options{PanelPort: 9000, IncludePanelPort: true, SSHPorts: []int{2222}}
	p := Policy{Enabled: true, Settings: Settings{
		SSH: Access{Mode: "sources", Sources: "198.51.100.1,2001:db8::/64"}, Panel: Access{Mode: "internal"},
	}}
	res, err := Generate(p, []Rule{{Enabled: true, Proto: "tcp", PortSpec: "22"}}, opt)
	if err != nil || len(res.ProtectedTCPPorts) != 0 {
		t.Fatalf("自定义策略不能残留自动放行: %+v %v", res.ProtectedTCPPorts, err)
	}
	input, forward, _ := strings.Cut(res.Script, "chain forward {")
	for _, tc := range []struct{ chain, match string }{{input, "tcp dport "}, {forward, "meta l4proto tcp ct status dnat ct original proto-dst "}} {
		prev := -1
		for _, token := range []string{"ct state established", "10.0.0.0/8", "ip saddr 198.51.100.1 " + tc.match + "22 accept", "ip6 saddr 2001:db8::/64 " + tc.match + "22 accept", tc.match + "22 drop", tc.match + "2222 drop", tc.match + "9000 drop", tc.match + "@allow_tcp accept"} {
			pos := strings.Index(tc.chain, token)
			if pos <= prev {
				t.Fatalf("顺序不正确或缺少 %q:\n%s", token, tc.chain)
			}
			prev = pos
		}
	}
	opt.IncludePanelPort = false
	p.Settings.SSH = Access{}
	res, err = Generate(p, nil, opt)
	if err != nil || !slices.Equal(res.ProtectedTCPPorts, []int{22, 2222}) || strings.Contains(res.Script, "9000") {
		t.Fatalf("异机不应保护面板: %v", err)
	}
	opt.IncludePanelPort, opt.PanelPort = true, 2222
	if _, err = Generate(p, nil, opt); err == nil {
		t.Fatal("同端口不能设置两套不一致的策略")
	}
}

func TestManagementValidation(t *testing.T) {
	for _, a := range []Access{{Mode: "unknown"}, {Mode: "sources"}, {Mode: "sources", Sources: "# comment"}, {Mode: "sources", Sources: "invalid"}, {Mode: "sources", Sources: "0.0.0.0/0"}, {Mode: "sources", Sources: "::/0"}} {
		if _, err := (Settings{SSH: a}).Normalize(); err == nil {
			t.Fatalf("不应接受: %+v", a)
		}
	}
}

func TestPublicPortOverlapPreservesScopeAndCounters(t *testing.T) {
	rules := []Rule{
		{Enabled: true, Proto: ProtoBoth, PortSpec: "20-25"},
		{Enabled: true, Proto: ProtoTCP, PortSpec: "24-27"},
		{Enabled: true, Proto: ProtoTCP, PortSpec: "21"},
		{Enabled: true, Proto: ProtoUDP, PortSpec: "25-35", SourceCIDR: "192.0.2.1"},
	}
	res, err := Generate(Policy{Enabled: true}, rules, Options{IncludePanelPort: true, PanelPort: 26})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"elements = { 20-27 }", "elements = { 20-25 }", `tcp dport 21 counter comment "zjp:rule:2"`, "ip saddr 192.0.2.1 udp dport 25-35 accept"} {
		if !strings.Contains(res.Script, want) {
			t.Errorf("缺少 %q", want)
		}
	}
	if !slices.Equal(res.ProtectedTCPPorts, []int{22, 26}) || !slices.Equal(res.AllowTCP, []int{21, 22, 26}) || len(res.AllowUDP) != 0 {
		t.Fatal("合并集合不应改变独立端口或管理端口快照")
	}
}

func TestCountersUseEnabledSnapshotOrder(t *testing.T) {
	rules := []Rule{{ID: 5, Enabled: false}, {ID: 9, Order: 20, Enabled: true, Proto: "both", PortSpec: "8443"}, {ID: 9, Order: 10, Enabled: true, Proto: "tcp", SourceCIDR: "198.51.100.1,2001:db8::/64"}}
	res, err := Generate(Policy{Enabled: true}, rules, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ip6 saddr 2001:db8::/64 meta l4proto tcp counter comment "zjp:rule:0"`, `udp dport 8443 counter comment "zjp:rule:1"`, `meta l4proto tcp ct status dnat ct original proto-dst 8443 counter comment "zjp:rule:1"`} {
		if !strings.Contains(res.Script, want) {
			t.Fatalf("缺少计数器 %q", want)
		}
	}
	if strings.Count(res.Script, `counter comment "zjp:rule:`) != 8 {
		t.Fatal("每条匹配表达式需独立计数")
	}
}
