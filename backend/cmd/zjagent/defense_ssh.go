package main

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	failedSSH      = regexp.MustCompile(`(?:^|: )Failed (password|publickey|keyboard-interactive(?:/pam)?) for (?:invalid user )?(\S+) from (\S+)(?: port (\d+))?`)
	invalidSSH     = regexp.MustCompile(`(?:^|: )Invalid user (\S+) from (\S+)(?: port (\d+))?`)
	maxSSH         = regexp.MustCompile(`(?:^|: )(?:Too many authentication failures|maximum authentication attempts exceeded)(?: for (?:invalid user )?(\S+))? from (\S+)(?: port (\d+))?`)
	acceptedSSH    = regexp.MustCompile(`(?:^|: )Accepted (password|publickey|keyboard-interactive(?:/pam)?) for (\S+) from (\S+)(?: port (\d+))?`)
	fingerprintSSH = regexp.MustCompile(`SHA256:[A-Za-z0-9+/]{32,64}`)
)

type authAttempt struct{ ip, user, port, method, kind, key string }

func parseAuth(line string) (a authAttempt, ok bool) {
	// 文件模式还有其他服务日志；仅接受 sshd 的 syslog 前缀，或 journalctl -o cat 的原消息。
	if strings.Contains(line, "]: ") && !strings.Contains(line, "sshd[") && !strings.Contains(line, "sshd-session[") {
		return a, false
	}
	if m := failedSSH.FindStringSubmatch(line); m != nil {
		a = authAttempt{m[3], m[2], m[4], m[1], "failed", ""}
	} else if m := invalidSSH.FindStringSubmatch(line); m != nil {
		a = authAttempt{m[2], m[1], m[3], "unknown", "invalid", ""}
	} else if m := maxSSH.FindStringSubmatch(line); m != nil {
		a = authAttempt{m[2], m[1], m[3], "unknown", "maximum", ""}
	} else if m := acceptedSSH.FindStringSubmatch(line); m != nil {
		a = authAttempt{m[3], m[2], m[4], m[1], "accepted", fingerprintSSH.FindString(line)}
	} else {
		return a, false
	}
	ip, err := netip.ParseAddr(a.ip)
	if err != nil || ip.Zone() != "" || len(a.user) > 128 {
		return a, false
	}
	a.ip = ip.Unmap().String()
	return a, true
}

const breakinCorrelate = 30 * time.Minute
const trackerLimit = 16384

type observed struct {
	at   time.Time
	what string
}
type attempts struct {
	recent   []observed
	reported time.Time
}
type offender struct {
	last  time.Time
	level int
}

// 单个 SSH 流独占 tracker，无锁；高基数来源有总量和每个窗口的双重上限。
type attackTracker struct {
	fails         map[string][]time.Time
	armed, report map[string]time.Time
	lastSev       map[string]string
	users         map[string]string
	sessions      map[string]observed
	groups        map[string]*attempts
	repeat        map[string]offender
	ban           func(map[string]any) (bool, string)
}

func newAttackTracker() *attackTracker {
	return &attackTracker{fails: map[string][]time.Time{}, armed: map[string]time.Time{}, report: map[string]time.Time{}, lastSev: map[string]string{}, users: map[string]string{}, sessions: map[string]observed{}, groups: map[string]*attempts{}, repeat: map[string]offender{}, ban: banIP}
}

type eventSink func(map[string]any)

func (t *attackTracker) sshLine(line string, emit eventSink) {
	p := currentPolicy()
	if !p.Enabled {
		return
	}
	a, ok := parseAuth(line)
	if !ok {
		return
	}
	now := time.Now()
	key := a.ip + "/" + a.port + "/" + a.user
	if a.kind == "accepted" {
		delete(t.sessions, key)
		t.accept(a, p, now, emit)
		return
	}
	if a.port != "" {
		prev := t.sessions[key]
		if len(t.sessions) < trackerLimit || !prev.at.IsZero() {
			t.sessions[key] = observed{now, a.kind}
		}
		// Invalid user、随后一次 Failed 以及会话终止摘要不重复计数。相同的多次 Failed 仍是独立尝试。
		if now.Sub(prev.at) < time.Minute && (a.kind == "maximum" || (a.kind == "failed" && prev.what == "invalid")) {
			return
		}
	}
	if p.LoginAudit {
		emit(map[string]any{"kind": "ssh_failed", "severity": "info", "ip": a.ip, "user": a.user, "method": a.method, "count": 1})
	}
	t.fail(a, p, now, emit)
}

func (t *attackTracker) correlate(label, key, value string, a authAttempt, now time.Time, window time.Duration, threshold int, distinct bool, emit eventSink) {
	if key == "" || value == "" {
		return
	}
	k := label + ":" + key
	g := t.groups[k]
	if g == nil {
		if len(t.groups) >= trackerLimit {
			return
		}
		g = &attempts{}
		t.groups[k] = g
	}
	keep := g.recent[:0]
	for _, item := range g.recent {
		if now.Sub(item.at) < window && (!distinct || item.what != value) {
			keep = append(keep, item)
		}
	}
	g.recent = append(keep, observed{now, value})
	if len(g.recent) > threshold {
		g.recent = g.recent[1:]
	}
	if len(g.recent) >= threshold && now.Sub(g.reported) >= window {
		g.reported = now
		emit(map[string]any{"kind": label, "ip": a.ip, "user": a.user, "count": len(g.recent), "severity": "warn", "action": "alert"})
	}
}
func (t *attackTracker) fail(a authAttempt, p defensePolicy, now time.Time, emit eventSink) {
	ip := a.ip
	win := time.Duration(p.SSH.WindowSecs) * time.Second
	threshold := p.SSH.MaxFails
	if threshold < 3 || win <= 0 {
		return
	}
	arr, exists := t.fails[ip]
	if !exists && len(t.fails) >= trackerLimit {
		t.gc()
		if len(t.fails) >= trackerLimit {
			updateMonitor(func(h *defenseHealthReport) { h.LogStatus = "partial" })
			return
		}
	}
	for len(arr) > 0 && now.Sub(arr[0]) >= win {
		arr = arr[1:]
	}
	arr = append(arr, now)
	if len(arr) > 2*threshold {
		arr = arr[1:]
	}
	t.fails[ip] = arr
	if p.LoginAudit {
		t.correlate("ssh_sources", a.user, ip, a, now, win, max(3, min(10, threshold)), true, emit)
		t.correlate("ssh_accounts", ip, a.user, a, now, win, max(3, min(10, threshold)), true, emit)
		if win < time.Hour && len(arr) < threshold && now.Sub(t.report[ip]) >= time.Hour {
			t.correlate("ssh_slow", ip, a.user, a, now, time.Hour, threshold*2, false, emit)
		}
	}
	cnt := len(arr)
	if cnt < threshold {
		return
	}
	sev := "warn"
	if cnt >= threshold*2 {
		sev = "critical"
	}
	if now.Sub(t.report[ip]) < win && !(sev == "critical" && t.lastSev[ip] != "critical") {
		return
	}
	t.report[ip] = now
	t.armed[ip] = now
	t.lastSev[ip] = sev
	t.users[ip] = a.user
	code := "agent.event.detail.ssh_bruteforce"
	action := "alert"
	params := map[string]any{"minutes": int(win.Minutes()), "count": cnt, "user": a.user}
	if ipProtected(ip, p) {
		code += "_whitelisted"
	} else if p.SSH.AutoBan && currentPolicy().Enabled {
		sec := p.SSH.BanSeconds
		off := t.repeat[ip]
		if now.Sub(off.last) > 24*time.Hour {
			off = offender{}
		}
		if off.level > 0 && len(p.SSH.Ladder) > 0 {
			sec = p.SSH.Ladder[min(off.level, len(p.SSH.Ladder))-1]
		}
		if ok, msg := t.ban(map[string]any{"ip": ip, "seconds": sec}); ok {
			code += "_banned"
			action = "banned"
			params["seconds"] = sec
			if len(p.SSH.Ladder) > 0 && len(t.repeat) < trackerLimit {
				t.repeat[ip] = offender{now, off.level + 1}
			}
		} else {
			code += "_ban_failed"
			params["error"] = msg
		}
	}
	emit(map[string]any{"kind": "ssh_bruteforce", "severity": sev, "ip": ip, "user": a.user, "method": a.method, "count": cnt, "action": action, "detailCode": code, "detailParams": params, "detail": fmt.Sprintf("SSH %s: %d / %ds (%s)", ip, cnt, p.SSH.WindowSecs, action)})
}
func (t *attackTracker) accept(a authAttempt, p defensePolicy, now time.Time, emit eventSink) {
	ip := a.ip
	cnt := len(t.fails[ip])
	delete(t.fails, ip)
	if p.LoginAudit {
		trusted := false
		for _, n := range parseWhitelist(p.SSH.Trusted) {
			if n.Contains(net.ParseIP(ip)) {
				trusted = true
				break
			}
		}
		outside := len(p.SSH.Hours) > 0 && !slices.Contains(p.SSH.Hours, now.Hour())
		sev := "info"
		if outside || a.user == "root" && !trusted {
			sev = "warn"
		}
		emit(map[string]any{"kind": "ssh_login", "severity": sev, "ip": ip, "user": a.user, "method": a.method, "evidence": map[string]any{"fingerprint": a.key, "trusted": trusted, "outsideHours": outside}})
	}
	if at, ok := t.armed[ip]; !ok || now.Sub(at) > breakinCorrelate {
		return
	}
	same := t.users[ip] == a.user
	sev := "critical"
	if !same || a.method == "publickey" {
		sev = "warn"
	}
	delete(t.armed, ip)
	delete(t.users, ip)
	emit(map[string]any{"kind": "ssh_breakin", "severity": sev, "ip": ip, "user": a.user, "method": a.method, "count": cnt, "action": "alert", "evidence": map[string]any{"sameAccount": same}, "detailCode": "agent.event.detail.ssh_breakin", "detailParams": map[string]any{"ip": ip, "user": a.user}, "detail": "SSH " + ip + " -> " + a.user})
}
func (t *attackTracker) gc() {
	now := time.Now()
	win := time.Duration(currentPolicy().SSH.WindowSecs) * time.Second
	for ip, arr := range t.fails {
		if len(arr) == 0 || now.Sub(arr[len(arr)-1]) >= win {
			delete(t.fails, ip)
		}
	}
	for ip, at := range t.armed {
		if now.Sub(at) > breakinCorrelate {
			delete(t.armed, ip)
			delete(t.users, ip)
		}
	}
	for ip, at := range t.report {
		if now.Sub(at) > win*2 {
			delete(t.report, ip)
			delete(t.lastSev, ip)
		}
	}
	for k, a := range t.sessions {
		if now.Sub(a.at) > time.Minute {
			delete(t.sessions, k)
		}
	}
	for k, g := range t.groups {
		if len(g.recent) == 0 || now.Sub(g.recent[len(g.recent)-1].at) > max(win, time.Hour) {
			delete(t.groups, k)
		}
	}
	for ip, o := range t.repeat {
		if now.Sub(o.last) > 24*time.Hour {
			delete(t.repeat, ip)
		}
	}
}
