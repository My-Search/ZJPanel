package honeypot

import (
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"zjpanel/backend/internal/agentproto"
)

type fakeSSHCtl struct {
	mu          sync.Mutex
	running     bool
	starts      int
	stops       int
}

func (f *fakeSSHCtl) Running() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.running }
func (f *fakeSSHCtl) Stop() error   { f.mu.Lock(); defer f.mu.Unlock(); if f.running { f.running = false; f.stops++ }; return nil }
func (f *fakeSSHCtl) Start() error  { f.mu.Lock(); defer f.mu.Unlock(); if !f.running { f.running = true; f.starts++ }; return nil }
func (f *fakeSSHCtl) snapshot() (bool, int, int) { f.mu.Lock(); defer f.mu.Unlock(); return f.running, f.starts, f.stops }

func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}

func sshTry(t *testing.T, port int, user, pass string) {
	t.Helper()
	cfg := &ssh.ClientConfig{
		User: user, Auth: []ssh.AuthMethod{ssh.Password(pass)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 3 * time.Second,
	}
	conn, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)), cfg)
	if err == nil {
		_ = conn.Close()
	}
}

func takeoverPolicy(t *testing.T, chain []string, timeout, unlock int) agentproto.HoneypotPolicy {
	if timeout < 1 {
		timeout = 1
	}
	agentproto.TakeoverSSHPort = freePort(t)
	p := agentproto.DefaultHoneypotPolicy()
	p.Enabled = true
	p.TakeoverSSH = true
	p.HTTPDecoy = false
	p.UnlockChain = chain
	p.ChainTimeoutSecs = timeout
	p.UnlockSeconds = unlock
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTakeoverStopsRealSSHAndChainUnlocks(t *testing.T) {
	pol := takeoverPolicy(t, []string{"alpha", "beta"}, 2, 5)
	ctl := &fakeSSHCtl{running: true}
	eng := New(Config{Policy: pol, StateDir: t.TempDir(), SSH: ctl})
	defer eng.Close()
	waitFor(t, func() bool { return !ctl.Running() }, "接管后真实 SSH 应被停掉")
	if st := eng.Status(); st.ChainTotal != 2 || st.ChainProgress != 0 {
		t.Fatalf("初始进度异常: %+v", st)
	}
	sshTry(t, pol.SSHPort, "root", "wrong")
	sshTry(t, pol.SSHPort, "root", "alpha")
	waitFor(t, func() bool { return eng.Status().ChainProgress == 1 }, "第一个正确口令后进度应为 1")
	sshTry(t, pol.SSHPort, "root", "beta")
	waitFor(t, func() bool { return ctl.Running() }, "全部口令匹配后应启动真实 SSH")
}

func TestTakeoverChainTimeoutResetsProgress(t *testing.T) {
	pol := takeoverPolicy(t, []string{"alpha", "beta"}, 1, 5)
	ctl := &fakeSSHCtl{}
	eng := New(Config{Policy: pol, StateDir: t.TempDir(), SSH: ctl})
	defer eng.Close()
	sshTry(t, pol.SSHPort, "root", "alpha")
	waitFor(t, func() bool { return eng.Status().ChainProgress == 1 }, "进度应为 1")
	time.Sleep(1300 * time.Millisecond)
	if st := eng.Status(); st.ChainProgress != 0 {
		t.Fatalf("超时后进度应重置: %+v", st)
	}
	sshTry(t, pol.SSHPort, "root", "beta")
	if st := eng.Status(); st.ChainProgress != 0 {
		t.Fatalf("未从第一个开始的 beta 不应推进: %+v", st)
	}
}

func TestTakeoverUnlockAutoRelock(t *testing.T) {
	pol := takeoverPolicy(t, []string{"solo"}, 5, 1)
	ctl := &fakeSSHCtl{}
	events := make(chan agentproto.Event, 16)
	eng := New(Config{Policy: pol, StateDir: t.TempDir(), SSH: ctl, Emit: func(ev agentproto.Event) { events <- ev }})
	defer eng.Close()
	sshTry(t, pol.SSHPort, "root", "solo")
	waitFor(t, func() bool { return ctl.Running() }, "单口令匹配应解锁")
	waitFor(t, func() bool { return !ctl.Running() }, "超时后应自动收回真实 SSH")
	waitFor(t, func() bool {
		st := eng.Status()
		return !st.UnlockActive && !st.RealSSHRunning
	}, "解锁状态应清除")
}

func TestChainSecretsNeverLogged(t *testing.T) {
	pol := takeoverPolicy(t, []string{"topsecret1"}, 5, 5)
	ctl := &fakeSSHCtl{}
	events := make(chan agentproto.Event, 16)
	eng := New(Config{Policy: pol, StateDir: t.TempDir(), SSH: ctl, Emit: func(ev agentproto.Event) { events <- ev }})
	defer eng.Close()
	sshTry(t, pol.SSHPort, "root", "topsecret1")
	time.Sleep(300 * time.Millisecond)
	for {
		select {
		case ev := <-events:
			for _, v := range ev.Evidence {
				if s, ok := v.(string); ok && s == "topsecret1" {
					t.Fatalf("口令链原文进入了事件证据: %+v", ev)
				}
			}
		default:
			return
		}
	}
}
