package honeypot

import (
	"net"
	"time"

	"zjpanel/backend/internal/agentproto"
)

type SSHController interface {
	Stop() error
	Start() error
	Running() bool
}

type chainState struct {
	idx int
	at  time.Time
}

func chainContains(chain []string, secret string) bool {
	for _, s := range chain {
		if s == secret {
			return true
		}
	}
	return false
}

func (e *Engine) isChainSecret(secret string) bool {
	return chainContains(e.snapshotCfg().Policy.UnlockChain, secret)
}

func (e *Engine) tryUnlockChain(ip, secret string) bool {
	cfg := e.snapshotCfg()
	chain := cfg.Policy.UnlockChain
	if len(chain) == 0 || !cfg.Policy.TakeoverSSH {
		return false
	}
	if !chainContains(chain, secret) {
		return false
	}
	now := time.Now()
	timeout := time.Duration(cfg.Policy.ChainTimeoutSecs) * time.Second
	e.mu.Lock()
	if e.chain == nil {
		e.chain = map[string]*chainState{}
	}
	st := e.chain[ip]
	if st != nil && now.Sub(st.at) > timeout {
		delete(e.chain, ip)
		st = nil
	}
	if st == nil {
		if secret == chain[0] {
			if len(chain) == 1 {
				e.mu.Unlock()
				e.unlock(ip)
				return true
			}
			e.chain[ip] = &chainState{idx: 1, at: now}
		}
		e.mu.Unlock()
		return true
	}
	next := chain[st.idx]
	if secret == next {
		st.idx++
		st.at = now
		if st.idx >= len(chain) {
			delete(e.chain, ip)
			e.mu.Unlock()
			e.unlock(ip)
			return true
		}
		e.mu.Unlock()
		return true
	}
	if secret == chain[0] {
		e.chain[ip] = &chainState{idx: 1, at: now}
	}
	e.mu.Unlock()
	return true
}

func (e *Engine) chainStatusLocked(now time.Time) (progress, total int, ip string, expires int64) {
	total = len(e.cfg.Policy.UnlockChain)
	timeout := time.Duration(e.cfg.Policy.ChainTimeoutSecs) * time.Second
	for k, st := range e.chain {
		if now.Sub(st.at) > timeout {
			delete(e.chain, k)
			continue
		}
		if st.idx > progress || (st.idx == progress && ip == "") {
			progress, ip, expires = st.idx, k, st.at.Add(timeout).Unix()
		}
	}
	return
}

func (e *Engine) unlock(ip string) {
	cfg := e.snapshotCfg()
	if !cfg.Policy.TakeoverSSH || cfg.SSH == nil {
		return
	}
	e.mu.Lock()
	if e.unlocked {
		e.unlockIP = ip
		e.unlockUntil = time.Now().Add(time.Duration(cfg.Policy.UnlockSeconds) * time.Second)
		e.status.UnlockIP = ip
		e.status.UnlockUntil = e.unlockUntil.Unix()
		e.restartUnlockTimerLocked(cfg.Policy.UnlockSeconds)
		e.mu.Unlock()
		return
	}
	e.unlocked = true
	e.unlockIP = ip
	e.unlockUntil = time.Now().Add(time.Duration(cfg.Policy.UnlockSeconds) * time.Second)
	e.status.UnlockActive = true
	e.status.UnlockIP = ip
	e.status.UnlockUntil = e.unlockUntil.Unix()
	e.status.RealSSHRunning = true
	e.mu.Unlock()

	e.stopSSHListener()
	if err := cfg.SSH.Start(); err != nil {
		e.mu.Lock()
		e.status.SSHErr = "解锁真实 SSH 失败: " + err.Error()
		e.unlocked = false
		e.unlockIP = ""
		e.status.UnlockActive = false
		e.status.UnlockIP = ""
		e.status.RealSSHRunning = false
		e.mu.Unlock()
		e.restartSSHListener()
		return
	}
	e.emit(agentproto.Event{
		Kind: "hp_ssh_unlock", Severity: "warn", IP: ip, Action: "alert",
		Detail: "连续口令匹配，临时开放真实 SSH",
		Evidence: map[string]any{"seconds": cfg.Policy.UnlockSeconds},
	})
	e.mu.Lock()
	e.restartUnlockTimerLocked(cfg.Policy.UnlockSeconds)
	e.mu.Unlock()
}

func (e *Engine) restartUnlockTimerLocked(seconds int) {
	if e.unlockCancel != nil {
		close(e.unlockCancel)
	}
	cancel := make(chan struct{})
	e.unlockCancel = cancel
	go func() {
		t := time.NewTimer(time.Duration(seconds) * time.Second)
		defer t.Stop()
		select {
		case <-cancel:
			return
		case <-t.C:
			e.relock()
		}
	}()
}

func (e *Engine) relock() {
	cfg := e.snapshotCfg()
	e.mu.Lock()
	if !e.unlocked {
		e.mu.Unlock()
		return
	}
	ip := e.unlockIP
	e.unlocked = false
	e.unlockIP = ""
	e.unlockUntil = time.Time{}
	if e.unlockCancel != nil {
		close(e.unlockCancel)
		e.unlockCancel = nil
	}
	e.status.UnlockActive = false
	e.status.UnlockIP = ""
	e.status.UnlockUntil = 0
	e.status.RealSSHRunning = false
	e.mu.Unlock()

	if cfg.SSH != nil {
		_ = cfg.SSH.Stop()
	}
	if cfg.Policy.Enabled && cfg.Policy.TakeoverSSH {
		e.restartSSHListener()
		e.emit(agentproto.Event{
			Kind: "hp_ssh_relock", Severity: "info", IP: ip, Action: "alert",
			Detail: "临时开放到期，真实 SSH 已收回，蜜罐重新接管端口",
		})
	}
}

func (e *Engine) restoreRealSSH() {
	cfg := e.snapshotCfg()
	if cfg.SSH == nil {
		return
	}
	if cfg.SSH.Running() {
		return
	}
	if cfg.Policy.TakeoverSSH || e.realStopped {
		_ = cfg.SSH.Start()
		e.realStopped = false
	}
}

func (e *Engine) stopRealSSHForTakeover() error {
	cfg := e.snapshotCfg()
	if cfg.SSH == nil {
		return nil
	}
	if err := cfg.SSH.Stop(); err != nil {
		return err
	}
	e.realStopped = true
	return nil
}

func WaitPortFree(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		ln, err := net.Listen("tcp", "0.0.0.0:"+itoa(port))
		if err == nil {
			_ = ln.Close()
			return nil
		}
		last = err
		time.Sleep(50 * time.Millisecond)
	}
	return last
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

