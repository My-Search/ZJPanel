package agentproto

import (
	"testing"
)

func TestTakeoverPolicyNormalization(t *testing.T) {
	p := DefaultHoneypotPolicy()
	p.Enabled = true
	p.TakeoverSSH = true
	p.SSHPort = 2222
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	if p.SSHPort != TakeoverSSHPort {
		t.Fatalf("接管模式应强制为接管端口，实际 %d", p.SSHPort)
	}
	p.UnlockChain = []string{"a", "b"}
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	if p.ChainTimeoutSecs != 180 || p.UnlockSeconds != 180 {
		t.Fatalf("默认时长应为 180 秒: %+v", p)
	}
	p.TakeoverSSH = false
	p.SSHPort = 22
	if p.Normalize() == nil {
		t.Fatal("未接管时仍应拒绝 22")
	}
}

func TestUnlockChainValidation(t *testing.T) {
	p := DefaultHoneypotPolicy()
	p.UnlockChain = make([]string, 17)
	for i := range p.UnlockChain {
		p.UnlockChain[i] = "x"
	}
	if p.Normalize() == nil {
		t.Fatal("口令链超过 16 个应拒绝")
	}
	p = DefaultHoneypotPolicy()
	p.UnlockChain = []string{"ok", ""}
	if p.Normalize() == nil {
		t.Fatal("空口令应拒绝")
	}
	p = DefaultHoneypotPolicy()
	p.UnlockChain = []string{"a\nb"}
	if p.Normalize() == nil {
		t.Fatal("口令不允许换行")
	}
}
