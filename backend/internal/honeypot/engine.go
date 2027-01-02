package honeypot

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"zjpanel/backend/internal/agentproto"
)

type Config struct {
	Policy     agentproto.HoneypotPolicy
	Whitelist  []string
	BanPrivate bool
	Exceptions []agentproto.Exception
	StateDir   string
	HTTPBind   string
	Emit       func(agentproto.Event)
	Ban        func(ip string, seconds int) (bool, string, error)
	SSH        SSHController
}

type Engine struct {
	mu        sync.Mutex
	cfg       Config
	key       string
	cancel    context.CancelFunc
	sshLn     net.Listener
	httpLn    net.Listener
	status    agentproto.HoneypotStatus
	ipHits    map[string][]time.Time
	lastEmit  map[string]time.Time
	connsByIP map[string]int
	keys         *hostKeyCache
	lastSweep    time.Time
	rootCtx      context.Context
	sshCfg       *ssh.ServerConfig
	sshCancel    context.CancelFunc
	chain        map[string]*chainState
	unlocked     bool
	unlockIP     string
	unlockUntil  time.Time
	unlockCancel chan struct{}
	realStopped  bool
}

func New(cfg Config) *Engine {
	e := &Engine{
		ipHits:    map[string][]time.Time{},
		lastEmit:  map[string]time.Time{},
		connsByIP: map[string]int{},
		keys:      &hostKeyCache{},
	}
	e.Apply(cfg)
	return e
}

func (e *Engine) Apply(cfg Config) {
	if err := cfg.Policy.Normalize(); err != nil {
		e.mu.Lock()
		e.teardownLocked(true)
		e.cfg = Config{}
		e.key = ""
		e.status = agentproto.HoneypotStatus{State: "error", Err: err.Error()}
		e.mu.Unlock()
		return
	}
	b, _ := json.Marshal(cfg.Policy)
	key := string(b) + "|" + strings.Join(cfg.Whitelist, ",") + "|" + strconv.FormatBool(cfg.BanPrivate) + "|" + cfg.StateDir + "|" + cfg.HTTPBind
	for _, ex := range cfg.Exceptions {
		key += "|" + ex.IP + ex.Until.UTC().Format(time.RFC3339)
	}

	e.mu.Lock()
	if key == e.key && e.status.State != "error" {
		e.mu.Unlock()
		return
	}
	e.teardownLocked(false)
	e.cfg = cfg
	e.key = key
	e.ipHits = map[string][]time.Time{}
	e.lastEmit = map[string]time.Time{}
	e.chain = map[string]*chainState{}
	if !cfg.Policy.Enabled {
		e.restoreRealSSHLocked()
		e.status = agentproto.HoneypotStatus{State: "disabled", ChainTotal: len(cfg.Policy.UnlockChain)}
		e.mu.Unlock()
		return
	}
	if !cfg.Policy.TakeoverSSH {
		e.restoreRealSSHLocked()
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.rootCtx = ctx
	e.status = agentproto.HoneypotStatus{
		State:       "starting",
		HTTPDecoyOn: cfg.Policy.HTTPDecoy,
		TakeoverOn:  cfg.Policy.TakeoverSSH,
		ChainTotal:  len(cfg.Policy.UnlockChain),
	}
	e.mu.Unlock()

	if cfg.Policy.TakeoverSSH && cfg.SSH != nil {
		if err := e.stopRealSSHForTakeover(); err != nil {
			e.mu.Lock()
			e.status.SSHErr = "停止真实 SSH 失败: " + err.Error()
			e.mu.Unlock()
		} else if err := WaitPortFree(cfg.Policy.SSHPort, 5*time.Second); err != nil {
			e.mu.Lock()
			e.status.SSHErr = "等待 SSH 端口释放失败: " + err.Error()
			e.mu.Unlock()
		}
	}
	if e.status.SSHErr == "" {
		if err := e.startSSH(ctx); err != nil {
			e.mu.Lock()
			e.status.SSHErr = err.Error()
			e.mu.Unlock()
		}
	}
	if cfg.Policy.HTTPDecoy {
		if err := e.startHTTP(ctx); err != nil {
			e.mu.Lock()
			e.status.HTTPErr = err.Error()
			e.mu.Unlock()
		}
	}
	e.mu.Lock()
	switch {
	case e.status.SSHErr != "" && (e.status.HTTPErr != "" || !cfg.Policy.HTTPDecoy):
		e.status.State = "error"
	case e.status.SSHErr != "" || e.status.HTTPErr != "":
		e.status.State = "partial"
	default:
		e.status.State = "running"
	}
	e.mu.Unlock()
}

func (e *Engine) teardownLocked(restoreSSH bool) {
	cfg := e.cfg
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	if e.sshCancel != nil {
		e.sshCancel()
		e.sshCancel = nil
	}
	if e.sshLn != nil {
		_ = e.sshLn.Close()
		e.sshLn = nil
	}
	if e.httpLn != nil {
		_ = e.httpLn.Close()
		e.httpLn = nil
	}
	if e.unlockCancel != nil {
		close(e.unlockCancel)
		e.unlockCancel = nil
	}
	wasUnlocked := e.unlocked
	e.unlocked = false
	e.unlockIP = ""
	e.unlockUntil = time.Time{}
	e.chain = map[string]*chainState{}
	if restoreSSH && cfg.SSH != nil && (wasUnlocked || e.realStopped) {
		e.restoreRealSSHLocked()
	}
	e.realStopped = false
}

func (e *Engine) restoreRealSSHLocked() {
	cfg := e.cfg
	if cfg.SSH == nil {
		return
	}
	if !cfg.SSH.Running() {
		_ = cfg.SSH.Start()
	}
	e.realStopped = false
}

func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.teardownLocked(true)
	e.status = agentproto.HoneypotStatus{State: "disabled", ChainTotal: len(e.cfg.Policy.UnlockChain)}
}

func (e *Engine) Status() agentproto.HoneypotStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.status
	st.ChainTotal = len(e.cfg.Policy.UnlockChain)
	if e.status.State != "disabled" {
		st.ChainProgress, _, st.ChainIP, st.ChainExpiresAt = e.chainStatusLocked(time.Now())
	}
	return st
}

func (e *Engine) NginxSnippet(edgeWaf bool) string {
	e.mu.Lock()
	p := e.cfg.Policy
	running := e.status.HTTPErr == "" && e.status.HTTPAddr != "" && e.status.State != "disabled"
	e.mu.Unlock()
	if !p.Enabled || !p.HTTPDecoy || !running {
		return ""
	}
	return RenderNginxLocations(p.HTTPPort, edgeWaf)
}

func RenderNginxLocations(httpPort int, edgeWaf bool) string {
	var b strings.Builder
	b.WriteString("# ZJPanel native honeypot HTTP decoy (managed automatically)\n")
	fmt.Fprintf(&b, "location ~* ^/(?:%s)$ {\n", DecoyPattern)
	if edgeWaf {
		b.WriteString("    zjp_waf_preread \"off:0\";\n")
		b.WriteString("    access_by_lua 'return';\n")
	}
	fmt.Fprintf(&b, "    proxy_pass http://127.0.0.1:%d;\n", httpPort)
	b.WriteString(`    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Connection "";
    proxy_connect_timeout 3s;
    proxy_read_timeout 15s;
}
`)
	return b.String()
}

func (e *Engine) snapshotCfg() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

func (e *Engine) hit(ip string) (string, uint64) {
	cfg := e.snapshotCfg()
	now := time.Now()
	var count int
	e.mu.Lock()
	if now.Sub(e.lastSweep) >= time.Minute {
		e.lastSweep = now
		window := time.Duration(cfg.Policy.BanWindowSecs) * time.Second
		for ip, rows := range e.ipHits {
			if len(rows) == 0 || rows[len(rows)-1].Before(now.Add(-window)) {
				delete(e.ipHits, ip)
			}
		}
		for k, at := range e.lastEmit {
			if now.Sub(at) > emitRetention {
				delete(e.lastEmit, k)
			}
		}
		for ip, n := range e.connsByIP {
			if n <= 0 {
				delete(e.connsByIP, ip)
			}
		}
	}
	cutoff := now.Add(-time.Duration(cfg.Policy.BanWindowSecs) * time.Second)
	rows := e.ipHits[ip]
	keep := rows[:0]
	for _, t := range rows {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	keep = append(keep, now)
	e.ipHits[ip] = keep
	count = len(keep)
	e.mu.Unlock()

	n := uint64(count)
	if !cfg.Policy.AutoBan || count < cfg.Policy.BanThreshold {
		return "alert", n
	}
	if Protected(ip, cfg.Whitelist, cfg.BanPrivate, cfg.Exceptions, now) {
		return "alert", n
	}
	if cfg.Ban == nil {
		return "alert", n
	}
	ok, _, err := cfg.Ban(ip, cfg.Policy.BanSeconds)
	e.mu.Lock()
	if ok && err == nil {
		e.status.Bans++
		e.ipHits[ip] = nil
	}
	e.mu.Unlock()
	if ok && err == nil {
		e.emit(agentproto.Event{
			Kind: "hp_auto_ban", Severity: "warn", IP: ip, Action: "banned",
			Detail:   "蜜罐命中阈值自动封禁",
			Evidence: map[string]any{"hits": count, "seconds": cfg.Policy.BanSeconds},
		})
		return "banned", n
	}
	return "alert", n
}

var emitRetention = 10 * time.Minute

func (e *Engine) allowEmit(ip, channel string, minGap time.Duration) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := ip + "|" + channel
	now := time.Now()
	if last, ok := e.lastEmit[k]; ok && now.Sub(last) < minGap {
		return false
	}
	e.lastEmit[k] = now
	return true
}

func (e *Engine) emit(ev agentproto.Event) {
	cfg := e.snapshotCfg()
	if cfg.Emit != nil {
		if ev.Time.IsZero() {
			ev.Time = time.Now()
		}
		if ev.Count == 0 {
			ev.Count = 1
		}
		cfg.Emit(ev)
	}
}

func (e *Engine) incConns(ip string, delta int) (int, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.connsByIP[ip] += delta
	if e.connsByIP[ip] <= 0 {
		delete(e.connsByIP, ip)
	}
	total := 0
	for _, n := range e.connsByIP {
		total += n
	}
	e.status.ActiveConns = total
	return e.connsByIP[ip], total
}

func clientIPFromRemote(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err == nil {
		return host
	}
	return remote
}
