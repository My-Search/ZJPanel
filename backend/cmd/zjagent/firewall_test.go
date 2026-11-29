package main

import (
	"strings"
	"testing"
)

func TestParseNftTTL(t *testing.T) {
	cases := map[string]int{
		"3599s":       3599,
		"59m58s994ms": 3598,
		"1h2m3s":      3723,
		"2d":          172800,
		"500ms":       1,
		"":            1,
	}
	for in, want := range cases {
		if got := parseNftTTL(in); got != want {
			t.Errorf("parseNftTTL(%q)=%d, want %d", in, got, want)
		}
	}
}

func TestStructuralHashIgnoresBans(t *testing.T) {
	a := `table inet zjpanel {
	set banned {
		type ipv4_addr
		flags timeout
		elements = { 1.2.3.4 timeout 100s }
	}
	chain input { policy drop; }
}`
	b := `table inet zjpanel {
	set banned {
		type ipv4_addr
		flags timeout
		elements = { 5.6.7.8 timeout 10s }
	}
	chain input { policy drop; }
}`
	if structuralHash(a) != structuralHash(b) {
		t.Fatal("动态封禁元素不应影响结构哈希")
	}
	c := strings.Replace(a, "policy drop", "policy accept", 1)
	if structuralHash(a) == structuralHash(c) {
		t.Fatal("默认策略变化必须改变结构哈希")
	}
}

func TestNftInputDropConflict(t *testing.T) {
	// 自己的表、forward 默认拒绝都不算冲突（Docker 常把 FORWARD 设成 DROP）。
	if ok, _ := nftInputDropConflict(`table inet zjpanel {
	chain input {
		type filter hook input priority 0; policy drop;
	}
}`); ok {
		t.Fatal("面板自有表不应视为冲突")
	}
	if ok, _ := nftInputDropConflict(`table ip filter {
	chain FORWARD {
		type filter hook forward priority 0; policy drop;
	}
}`); ok {
		t.Fatal("forward 默认拒绝不应视为冲突")
	}
	if ok, detail := nftInputDropConflict(`table ip filter {
	chain INPUT {
		type filter hook input priority 0; policy drop;
	}
}`); !ok || !strings.Contains(detail, "INPUT") {
		t.Fatalf("input 默认拒绝应视为冲突: %v %q", ok, detail)
	}
}
