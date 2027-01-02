package main

import (
	"testing"

	"zjpanel/backend/internal/agentproto"
)

func TestHoneypotPolicyKeyChanges(t *testing.T) {
	p := defaultDefensePolicy()
	base := hpPolKey(p)
	p.Honeypot = &agentproto.HoneypotPolicy{Enabled: true, SSHPort: 2222, HTTPDecoy: true, HTTPPort: 18089}
	if hpPolKey(p) == base {
		t.Fatal("启用蜜罐后配置 key 必须变化")
	}
	p.Honeypot.AutoBan = true
	if hpPolKey(p) == hpPolKey(defaultDefensePolicy()) {
		t.Fatal("自动封禁开关变化必须触发重建")
	}
}
