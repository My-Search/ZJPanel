package security

import (
	"strings"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/wafdetect"
)

// 同一个出口在不同站点的正常操作不能拼成一次扫描或登录爆破。
type behavior struct {
	probes, probeSeconds                int
	targets                             []string
	failures, unauthorized, authSeconds int
	succeeded                           bool
	probePath, loginPath                string
}

// 告警使用整窗；封禁只看本次开启、当前范围内的请求。通常两者共用秒桶，
// 只有同一秒切换策略且同一来源再次访问时，才需要单独记录切换后的部分。
type behaviorSample struct {
	all      behavior
	eligible *behavior
	epoch    uint64
}

type behaviorWindow struct {
	all, eligible behavior
}

const distinctProbes = 5

func (v *behavior) target(name string) {
	if len(v.targets) >= distinctProbes {
		return
	}
	for _, t := range v.targets {
		if t == name {
			return
		}
	}
	v.targets = append(v.targets, name)
}

func isSensitivePath(p string) bool { return wafdetect.ProbeTarget(p) != "" }

func isLoginPath(p string) bool {
	p = strings.TrimRight(p, "/")
	name := p[strings.LastIndexByte(p, '/')+1:]
	switch strings.ToLower(name) {
	case "login", "signin", "sign-in", "login.php", "wp-login.php", "login.aspx", "login.jsp":
		return true
	}
	return false
}

// 只统计明确失败的探测；成功的后台、插件和静态资源请求不能当作扫描证据。
func (b *bucket) recordBehavior(site, ip, method, rawPath string, status int, auto bool, epoch uint64) {
	login := method == "POST" && isLoginPath(rawPath)
	var target string
	if status == 401 || status == 403 || status == 404 || status == 410 {
		target = wafdetect.ProbeTarget(wafdetect.LogPath(rawPath))
	}
	if !login && target == "" {
		return
	}
	key := siteClient{site, ip}
	sample := b.behavior[key]
	if sample == nil {
		sample = &behaviorSample{epoch: epoch}
		if auto {
			sample.eligible = &sample.all
		}
		b.behavior[key] = sample
	}
	if target != "" {
		b.ipPath[ip] = rawPath
	}
	sample.all.record(target, rawPath, login, status)
	if auto {
		if sample.epoch != epoch || sample.eligible == nil {
			sample.epoch, sample.eligible = epoch, &behavior{}
		}
		if sample.eligible != &sample.all {
			sample.eligible.record(target, rawPath, login, status)
		}
	}
}

func (v *behavior) record(target, rawPath string, login bool, status int) {
	if target != "" {
		v.probes++
		v.target(target)
		v.probePath = rawPath
	}
	if login {
		switch {
		case status == 401 || status == 403:
			v.failures++
			v.loginPath = rawPath
			if status == 401 {
				v.unauthorized++
			}
		case status >= 200 && status < 400:
			v.succeeded = true
		}
	}
}

func (w *win) mergeBehavior(b *bucket, epoch uint64) {
	for k, sample := range b.behavior {
		v := w.behavior[k]
		if v == nil {
			v = &behaviorWindow{}
			w.behavior[k] = v
		}
		v.all.merge(&sample.all)
		if sample.epoch == epoch && sample.eligible != nil {
			v.eligible.merge(sample.eligible)
		}
	}
}

// 每个桶只贡献一个独立秒次。只保留足以判定的不同目标，不存查询串。
func (v *behavior) merge(one *behavior) {
	if one.probes > 0 {
		v.probes += one.probes
		v.probeSeconds++
		v.probePath = one.probePath
		for _, target := range one.targets {
			v.target(target)
		}
	}
	if one.failures > 0 {
		v.loginPath = one.loginPath
		v.failures += one.failures
	}
	if one.unauthorized > 0 {
		v.authSeconds++
		v.unauthorized += one.unauthorized
	}
	v.succeeded = v.succeeded || one.succeeded
}

func (s *Service) behaviorBans(w *win, now time.Time) []autoBan {
	var bans []autoBan
	for k, window := range w.behavior {
		v, eligible := &window.all, &window.eligible
		ip := k.ip
		auto := s.view.AutoBan && logmap.KnownSite(k.site) && ip != "-"
		site := ""
		if s.view.SiteAutoBan {
			site = k.site
		}
		if len(v.targets) >= distinctProbes {
			s.emit("扫描探测", "warn", k.site, ip, w.ipCountry[ip], v.probePath, w.ipUA[ip], i18n.L("security.detail.sensitive", map[string]any{"n": v.probes}), v.probes, now)
			if auto && len(eligible.targets) >= distinctProbes && eligible.probes >= 20 && eligible.probeSeconds >= 3 {
				bans = append(bans, autoBan{BanEpoch: s.view.banEpoch, Site: site, IP: ip, Reason: i18n.L("security.ban.sensitive_path", nil)})
			}
		}
		if v.failures >= 8 && !v.succeeded {
			// 403 可能仅表示权限不足，不能单凭它触发封禁。
			severity := "warn"
			if v.unauthorized >= 8 && v.authSeconds >= 3 {
				severity = "critical"
			}
			s.emit("暴力破解", severity, k.site, ip, w.ipCountry[ip], v.loginPath, w.ipUA[ip], i18n.L("security.detail.login_fail", map[string]any{"n": v.failures}), v.failures, now)
			if auto && eligible.unauthorized >= 20 && eligible.authSeconds >= 3 {
				bans = append(bans, autoBan{BanEpoch: s.view.banEpoch, Site: site, IP: ip, Reason: i18n.L("security.ban.login_bruteforce", nil)})
			}
		}
	}
	return bans
}
