package security

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zjpanel/backend/internal/nginx"
)

func (s *Service) applyPolicy() (string, error) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	p := s.PolicyCopy()
	return s.publish(&p, false)
}

// 所有策略写操作先持 applyMu，再取副本。任何一步失败都不更新内存、信任网段和前端状态。
// nginx -t 和重载期间，检测继续使用上次提交的只读策略。
func (s *Service) publish(p *Policy, persist bool) (string, error) {
	conf, inc, warnings := s.render(p)
	panelInc := s.panelSecurityInclude(inc)
	var probe nginx.Probe
	version := uint64(time.Now().UnixNano())
	if s.cfg.WAFSocket != "" && s.nginx.Available() {
		probe = nginx.Probe(s.cfg.WAFSocket + ".policy")
		marker, err := probe.Config(version)
		if err != nil {
			return "", err
		}
		conf += marker
	}
	for _, w := range warnings {
		slog.Warn("安全策略下发告警", "warn", w)
	}
	base := s.cfg.NginxPrefix
	main := filepath.Join(base, "conf.d", "zjp-security.conf")
	server := filepath.Join(base, nginx.SecurityIncludeRel)
	panelServer := filepath.Join(base, nginx.PanelSecurityIncludeRel)
	honeypotFile := filepath.Join(base, nginx.HoneypotIncludeRel)
	hpSnippet := s.honeypotSnippet()
	hpEnabled := hpSnippet != ""
	var sitePaths []string
	if !s.migrated || hpEnabled != s.hpApplied {
		for _, folder := range []string{"sites-available", "sites-enabled"} {
			dir := filepath.Join(base, folder)
			entries, err := os.ReadDir(dir)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return "", err
			}
			for _, e := range entries {
				if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".conf") {
					continue
				}
				path := filepath.Join(dir, e.Name())
				b, err := os.ReadFile(path)
				if err != nil {
					return "", err
				}
				next := nginx.EnsureSecurityInclude(string(b), base)
				if hpEnabled {
					next = nginx.EnsureHoneypotInclude(next, base)
				} else {
					next = nginx.RemoveHoneypotInclude(next, base)
				}
				if next != string(b) {
					sitePaths = append(sitePaths, path)
				}
			}
		}
	}
	paths := append([]string{main, server, panelServer}, sitePaths...)
	if hpEnabled {
		paths = append(paths, honeypotFile)
	} else if _, err := os.Stat(honeypotFile); err == nil {
		paths = append(paths, honeypotFile)
	}
	out, err := s.nginx.ApplyProbedConfigChange(paths, func() error {
		files := map[string]string{main: conf, server: inc, panelServer: panelInc}
		if hpEnabled {
			files[honeypotFile] = hpSnippet
		}
		for path, content := range files {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(content), 0644); err != nil {
				return err
			}
		}
		if !hpEnabled {
			if err := os.Remove(honeypotFile); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		for _, path := range sitePaths {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			next := nginx.EnsureSecurityInclude(string(b), base)
			if hpEnabled {
				next = nginx.EnsureHoneypotInclude(next, base)
			} else {
				next = nginx.RemoveHoneypotInclude(next, base)
			}
			if err = os.WriteFile(path, []byte(next), 0644); err != nil {
				return err
			}
		}
		return nil
	}, func() error {
		if persist {
			return s.savePolicy(p)
		}
		return nil
	}, probe, version)
	if err != nil {
		return out, err
	}
	s.migrated = true
	s.hpApplied = hpEnabled
	v := s.withRealIPSupport(policyViewOf(p))
	v.RealIPWarning = strings.Join(warnings, "；")
	if persist {
		s.setTrusted(p.Whitelist)
		s.setProtected(p.RealIPFrom)
	}
	s.mu.Lock()
	if persist {
		s.pol.Store(p)
	}
	s.view = v
	s.mu.Unlock()
	return out, nil
}

func (s *Service) changeBlock(country, remove bool, site, value string, minutes int, reason string, auto bool) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	p := s.PolicyCopy()
	value = strings.TrimSpace(value)
	if site != "" && (!validBanSite(site) || net.ParseIP(value) == nil) {
		return fmt.Errorf("无效的站点 IP 封禁")
	}
	list := &p.BlockIPs
	if country {
		value = strings.ToUpper(value)
		list = &p.BlockCountries
		if len(value) != 2 {
			return fmt.Errorf("国家码必须是两位 ISO 代码")
		}
		if !remove {
			if _, err := s.cidrsFor(value); err != nil {
				return err
			}
		}
	} else if !remove {
		if err := validIPOrCIDR(value); err != nil {
			return fmt.Errorf("不是合法的 IP/CIDR")
		}
		if ipInList(value, p.Whitelist) {
			return fmt.Errorf("该地址在白名单中，拒绝封禁")
		}
	}
	now := time.Now()
	p.UpdatedAt = now
	idx := slices.IndexFunc(*list, func(b Block) bool { return b.Site == site && b.Value == value })
	if remove {
		if idx < 0 {
			return fmt.Errorf("未找到该封禁项")
		}
		*list = slices.DeleteFunc(*list, func(b Block) bool { return b.Site == site && b.Value == value })
	} else {
		b := Block{Site: site, Value: value, Reason: reason, CreatedAt: now, Auto: auto}
		if minutes > 0 {
			b.Until = now.Add(time.Duration(minutes) * time.Minute)
		}
		if idx < 0 {
			*list = append(*list, b)
		} else {
			(*list)[idx] = b
		}
	}
	_, err := s.publish(&p, true)
	return err
}
func (s *Service) BlockIP(ip string, minutes int, reason string, auto bool) error {
	return s.changeBlock(false, false, "", ip, minutes, reason, auto)
}
func (s *Service) UnblockIP(ip string) error { return s.UnblockSiteIP("", ip) }
func (s *Service) UnblockSiteIP(site, ip string) error {
	return s.changeBlock(false, true, site, ip, 0, "", false)
}
func (s *Service) BlockSiteIP(site, ip string, minutes int, reason string) error {
	return s.changeBlock(false, false, site, ip, minutes, reason, false)
}
func (s *Service) BlockCountry(code string, minutes int, reason string, auto bool) error {
	return s.changeBlock(true, false, "", code, minutes, reason, auto)
}
func (s *Service) UnblockCountry(code string) error {
	return s.changeBlock(true, true, "", code, 0, "", false)
}

// 失败保留旧状态，下个 tick 重试；无到期项时不复制整份策略。
func (s *Service) expireBlocks(now time.Time) error {
	expired := func(b Block) bool { return !b.Until.IsZero() && !b.Until.After(now) }
	current := s.pol.Load()
	if !slices.ContainsFunc(current.BlockIPs, expired) && !slices.ContainsFunc(current.BlockCountries, expired) {
		return nil
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	p := s.PolicyCopy()
	p.BlockIPs = slices.DeleteFunc(p.BlockIPs, expired)
	p.BlockCountries = slices.DeleteFunc(p.BlockCountries, expired)
	p.UpdatedAt = now
	_, err := s.publish(&p, true)
	return err
}
