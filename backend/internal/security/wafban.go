package security

import (
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strings"
	"time"

	"zjpanel/backend/internal/logmap"
)

var banSite = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,252}$`)

func validBanSite(site string) bool {
	return logmap.KnownSite(site) && banSite.MatchString(site)
}

// 不拼进全局 geo；使用与日志相同的 Nginx server_name，而非来访 Host。
func renderSiteBans(b *strings.Builder, p *Policy) bool {
	seen := map[string]bool{}
	for _, block := range p.BlockIPs {
		if !validBanSite(block.Site) || ipInList(block.Value, p.Whitelist) {
			continue
		}
		ip := net.ParseIP(block.Value)
		if ip == nil {
			continue
		}
		key := logmap.SiteIPKey(block.Site, ip.String())
		if seen[key] {
			continue
		}
		if len(seen) == 0 {
			b.WriteString("map \"$server_name|$remote_addr\" $zjp_site_blocked {\n    default 0;\n")
		}
		seen[key] = true
		// 超出默认 map 哈希桶的长键不要求修改用户的 http 全局指令。
		if len(key) > 46 {
			key = "~*^" + regexp.QuoteMeta(key) + "$"
		}
		fmt.Fprintf(b, "    %s 1;\n", key)
	}
	if len(seen) > 0 {
		b.WriteString("}\n")
	}
	return len(seen) > 0
}

type BanRequest struct {
	BanEpoch *uint64 // 异步任务必带采集时的版本；直接同步调用没有排队窗口
	Site     string
	IP       string
	Minutes  int
	Reason   string
	OnlyNew  bool
	Until    time.Time // 重试沿用首次命中的到期时间，避免因重试意外延长封禁
}

func (s *Service) BlockBatch(bans []autoBan) error {
	reqs := make([]BanRequest, 0, len(bans))
	for _, b := range bans {
		reqs = append(reqs, BanRequest{BanEpoch: &b.BanEpoch, Site: b.Site, IP: b.IP, Reason: b.Reason, Minutes: 60, OnlyNew: true})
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
		exists[logmap.SiteIPKey(b.Site, b.Value)] = i
	}
	for _, r := range reqs {
		ip := strings.TrimSpace(r.IP)
		key := logmap.SiteIPKey(r.Site, ip)
		// 切换范围后取消旧队列，禁止把失去站点信息的请求升级为全局封禁。
		if r.BanEpoch != nil && *r.BanEpoch != p.BanEpoch || p.SiteAutoBan != (r.Site != "") ||
			r.Site != "" && (!validBanSite(r.Site) || net.ParseIP(ip) == nil) {
			result[key] = "cancelled"
			continue
		}
		if !p.AutoBan {
			result[key] = "observe"
			continue
		}
		if validIPOrCIDR(ip) != nil || ipInList(ip, p.Whitelist) || s.IsProtectedProxy(ip) {
			result[key] = "exempt"
			if s.IsProtectedProxy(ip) && now.Sub(s.protectWarnAt) > 10*time.Minute {
				s.protectWarnAt = now
				slog.Warn("已拒绝自动封禁 CDN/反代节点地址，请检查真实 IP 还原")
			}
			continue
		}
		until := r.Until
		if !until.IsZero() && !until.After(now) {
			result[key] = "cancelled"
			continue
		}
		if until.IsZero() && r.Minutes > 0 {
			until = now.Add(time.Duration(r.Minutes) * time.Minute)
		}
		if i, ok := exists[key]; ok {
			old := p.BlockIPs[i]
			if r.OnlyNew || old.Until.IsZero() || until.IsZero() || !old.Until.Before(until) {
				result[key] = "existing"
				continue
			}
			p.BlockIPs[i].Until = until
			p.BlockIPs[i].Reason = r.Reason
		} else {
			exists[key] = len(p.BlockIPs)
			p.BlockIPs = append(p.BlockIPs, Block{Site: r.Site, Value: ip, Until: until, Reason: r.Reason, CreatedAt: now, Auto: true})
		}
		changed = true
		result[key] = "submitted"
		if !p.Enabled || p.Observe || !s.nginx.Available() {
			result[key] = "configured"
		}
	}
	if !changed {
		return result, nil
	}
	p.UpdatedAt = now
	if _, err := s.publish(&p, true); err != nil {
		for key, status := range result {
			if status == "submitted" || status == "configured" {
				result[key] = "failed"
			}
		}
		return result, err
	}
	// 只有带探针的部署且整个事务成功，才将下发升级为已核验加载。
	if s.cfg.WAFSocket != "" {
		for key, status := range result {
			if status == "submitted" {
				result[key] = "applied"
			}
		}
	}
	return result, nil
}
