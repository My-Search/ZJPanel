package security

import (
	"log/slog"
	"strings"
	"time"
)

type BanRequest struct {
	IP      string
	Minutes int
	Reason  string
	OnlyNew bool
	Until   time.Time // 重试沿用首次命中的到期时间，避免因重试意外延长封禁
}

func (s *Service) BlockBatch(bans []autoBan) error {
	reqs := make([]BanRequest, 0, len(bans))
	for _, b := range bans {
		reqs = append(reqs, BanRequest{IP: b.IP, Reason: b.Reason, Minutes: 60, OnlyNew: true})
	}
	_, err := s.BanAuto(reqs)
	return err
}

func (s *Service) BanAuto(reqs []BanRequest) (int, error) {
	result, err := s.BanResults(reqs)
	added := 0
	for _, status := range result {
		if status == "applied" || status == "submitted" || status == "configured" {
			added++
		}
	}
	return added, err
}

// 返回每个 IP 的实际下发结果，不将手动永久封禁或豁免计作本批成功。
func (s *Service) BanResults(reqs []BanRequest) (map[string]string, error) {
	result := map[string]string{}
	if len(reqs) == 0 {
		return result, nil
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	p := s.PolicyCopy()
	now := time.Now()
	changed := false
	exists := map[string]int{}
	for i, b := range p.BlockIPs {
		exists[b.Value] = i
	}
	for _, r := range reqs {
		ip := strings.TrimSpace(r.IP)
		if !p.AutoBan {
			result[ip] = "observe"
			continue
		}
		if validIPOrCIDR(ip) != nil || ipInList(ip, p.Whitelist) || s.isProtectedProxy(ip) {
			result[ip] = "exempt"
			if s.isProtectedProxy(ip) && now.Sub(s.protectWarnAt) > 10*time.Minute {
				s.protectWarnAt = now
				slog.Warn("已拒绝自动封禁 CDN/反代节点地址，请检查真实 IP 还原")
			}
			continue
		}
		until := r.Until
		if !until.IsZero() && !until.After(now) {
			result[ip] = "cancelled"
			continue
		}
		if until.IsZero() && r.Minutes > 0 {
			until = now.Add(time.Duration(r.Minutes) * time.Minute)
		}
		if i, ok := exists[ip]; ok {
			old := p.BlockIPs[i]
			if r.OnlyNew || old.Until.IsZero() || until.IsZero() || !old.Until.Before(until) {
				result[ip] = "existing"
				continue
			}
			p.BlockIPs[i].Until = until
			p.BlockIPs[i].Reason = r.Reason
		} else {
			exists[ip] = len(p.BlockIPs)
			p.BlockIPs = append(p.BlockIPs, Block{Value: ip, Until: until, Reason: r.Reason, CreatedAt: now, Auto: true})
		}
		changed = true
		result[ip] = "submitted"
		if !p.Enabled || p.Observe || !s.nginx.Available() {
			result[ip] = "configured"
		}
	}
	if !changed {
		return result, nil
	}
	p.UpdatedAt = now
	if _, err := s.publish(&p, true); err != nil {
		for ip, status := range result {
			if status == "submitted" || status == "configured" {
				result[ip] = "failed"
			}
		}
		return result, err
	}
	// 只有带探针的部署且整个事务成功，才将下发升级为已核验加载。
	if s.cfg.WAFSocket != "" {
		for ip, status := range result {
			if status == "submitted" {
				result[ip] = "applied"
			}
		}
	}
	return result, nil
}
