package agentproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHoneypotDefaultsObserveOnly(t *testing.T) {
	p := DefaultHoneypotPolicy()
	if p.AutoBan {
		t.Fatal("默认必须只观察，autoBan=false")
	}
	if p.SSHPort != 2222 || p.HTTPPort != 18089 || p.BanThreshold != 3 {
		t.Fatalf("默认值异常: %+v", p)
	}
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	bad := DefaultHoneypotPolicy()
	bad.SSHPort = 22
	if bad.Normalize() == nil {
		t.Fatal("SSH 端口 22 必须拒绝")
	}
	bad2 := DefaultHoneypotPolicy()
	bad2.HTTPPort = bad2.SSHPort
	if bad2.Normalize() == nil {
		t.Fatal("HTTP 端口不能与 SSH 相同")
	}
}

func TestDefensePolicyHoneypotOptionalHashCompatibility(t *testing.T) {
	p := DefaultDefensePolicy()
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "honeypot") {
		t.Fatalf("未配置蜜罐时策略 JSON 不应含 honeypot: %s", b)
	}
	p.Honeypot = &HoneypotPolicy{Enabled: true, SSHPort: 2222, HTTPDecoy: true, HTTPPort: 18089, AutoBan: false}
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(p)
	if !strings.Contains(string(b2), "honeypot") {
		t.Fatalf("配置蜜罐后策略 JSON 应含 honeypot: %s", b2)
	}
}
