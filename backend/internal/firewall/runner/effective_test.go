package runner

import (
	"slices"
	"strings"
	"testing"

	"zjpanel/backend/internal/firewall"
)

func TestFirewallRuleCountersDoNotDrift(t *testing.T) {
	const sample = `table inet zjpanel {
	chain pf_allow {
		meta nfproto ipv4 tcp dport 8000 accept
	}
	chain input {
		tcp dport 80 counter packets 3 bytes 120 comment "zjp:rule:0"
		udp dport 53 counter packets 0 bytes 0 comment "zjp:rule:1"
	}
	chain forward {
		meta l4proto tcp ct status dnat ct original proto-dst 80 counter packets 1 bytes 80 comment "zjp:rule:0"
	}
}`
	hits := readCounters(sample, 3)
	if len(hits) != 2 || hits[0] != (ruleHits{4, 200}) || hits[1] != (ruleHits{}) {
		t.Fatalf("汇总错误: %+v", hits)
	}
	if !slices.Equal(readForwardChain(sample), []string{"meta nfproto ipv4 tcp dport 8000 accept"}) {
		t.Fatal("独立链读取错误")
	}
	if structuralHash(sample) != structuralHash(strings.ReplaceAll(sample, "packets 3 bytes 120", "packets 9999 bytes 2555555")) {
		t.Fatal("动态计数不应判作漂移")
	}
	for _, modified := range []string{strings.ReplaceAll(sample, "rule:1", "rule:2"), strings.ReplaceAll(sample, "dport 53", "dport 54")} {
		if structuralHash(sample) == structuralHash(modified) {
			t.Fatal("不能忽略匹配或索引的变化")
		}
	}
}

func TestFirewallEffectiveUsesExecutionSnapshot(t *testing.T) {
	res, err := firewall.Generate(firewall.Policy{Enabled: true}, nil, firewall.Options{})
	if err != nil {
		t.Fatal(err)
	}
	snap := &Snapshot{Enabled: true, Script: res.Script, SSHPorts: []int{22}, LocalMode: true, PanelPort: 9000, Rules: []firewall.Rule{{PortSpec: "80", Enabled: true}}}
	st := &State{Status: firewall.StatusRolledBack, Revision: 4, AppliedRevision: 3, Active: snap}
	if got := effectivePolicy(st, snap, false, ""); got["revision"] != int64(3) || got["panelPort"] != 9000 {
		t.Fatalf("回滚后应取上次已确认版本: %+v", got)
	}
	st.Status = firewall.StatusPending
	if got := effectivePolicy(st, snap, false, ""); got["revision"] != int64(4) {
		t.Fatal("待确认时也需呈现实际执行版本")
	}
	if effectivePolicy(st, snap, true, "") != nil || effectivePolicy(st, nil, false, "") != nil {
		t.Fatal("漂移或无快照时不能展示有效态")
	}
}
