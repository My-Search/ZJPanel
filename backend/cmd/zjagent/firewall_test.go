package main

import (
	"encoding/json"
	"testing"
)

func TestFwBool(t *testing.T) {
	cases := []struct {
		in   any
		want bool
	}{
		{true, true},
		{false, false},
		{"true", true},
		{"1", true},
		{"false", false},
		{"", false},
		{float64(1), true},
		{float64(0), false},
		{1, true},
		{nil, false},
		{[]any{}, false},
	}
	for _, c := range cases {
		if got := fwBool(c.in); got != c.want {
			t.Errorf("fwBool(%v)=%v，期望 %v", c.in, got, c.want)
		}
	}
}

func TestFirewallStatusJSONShape(t *testing.T) {
	// 不需要真实 nft：状态接口在缺少 nftables 时也必须返回可解析的完整结构，
	// 前端据此显示「本机防火墙不可用」而不是整页报错。
	raw := firewallStatusJSON()
	var st map[string]any
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("状态 JSON 不可解析: %v\n%s", err, raw)
	}
	for _, key := range []string{"backend", "active", "rules", "bans", "managed", "conflict", "nftAvailable"} {
		if _, ok := st[key]; !ok {
			t.Fatalf("状态缺少字段 %q: %s", key, raw)
		}
	}
	managed, ok := st["managed"].(map[string]any)
	if !ok {
		t.Fatalf("managed 应为对象: %T", st["managed"])
	}
	if managed["status"] == "" {
		t.Fatalf("managed.status 不应为空: %v", managed)
	}
	if _, ok := managed["protectedTcpPorts"].([]any); !ok {
		// 空快照时 protectedTcpPorts 允许缺失；这里只要求存在时是数组。
		if managed["protectedTcpPorts"] != nil {
			t.Fatalf("protectedTcpPorts 应为数组: %T", managed["protectedTcpPorts"])
		}
	}
}
