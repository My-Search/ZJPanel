package security

import (
	"fmt"
	"net"
	"strings"
	"time"

	"zjpanel/backend/internal/i18n"
)

func (s *Service) DryRun(kind, value, site string) (*DryRunResult, error) {
	value = strings.TrimSpace(value)
	if site != "" && (kind != "ip" || !validBanSite(site) || net.ParseIP(value) == nil) {
		return nil, fmt.Errorf("无效的站点 IP 封禁")
	}
	res := &DryRunResult{Kind: kind, Value: value, Minutes: 5}
	var matches func(string, string) bool
	switch kind {
	case "country":
		code := strings.ToUpper(value)
		if len(code) != 2 {
			return nil, fmt.Errorf("国家码必须是两位 ISO 代码")
		}
		// GeoIP 遍历不占用 ingest 所需的锁。
		cidrs, err := s.cidrsFor(code)
		if err != nil {
			return nil, err
		}
		res.MatchedCIDRs = len(cidrs)
		matches = func(_, country string) bool { return country == code }
	case "ip":
		if addr := net.ParseIP(value); addr != nil {
			matches = func(ip, _ string) bool { return addr.Equal(net.ParseIP(ip)) }
		} else {
			_, n, err := net.ParseCIDR(value)
			if err != nil {
				return nil, fmt.Errorf("不是合法的 IP/CIDR")
			}
			matches = func(ip, _ string) bool { return n.Contains(net.ParseIP(ip)) }
		}
	default:
		return nil, fmt.Errorf("未知预演类型: %s", kind)
	}
	cut := time.Now().Add(-5 * time.Minute)
	seen := map[string]bool{}
	haveData := false
	s.mu.Lock()
	for _, b := range s.buckets {
		if b.t.Before(cut) {
			continue
		}
		// 同一秒内一个来源可以访问多个站点，不能用首个站点代替全部访问。
		for source, count := range b.siteRequests {
			if site != "" && source.site != site {
				continue
			}
			haveData = true
			if matches(source.ip, b.ipCountry[source.ip]) {
				res.Requests += count.total
				res.OK += count.ok
				seen[source.ip] = true
			}
		}
	}
	s.mu.Unlock()
	res.IPs = int64(len(seen))
	if res.Requests > 0 {
		res.OKPct = float64(res.OK) * 100 / float64(res.Requests)
	}
	switch {
	case !haveData:
		res.Warning = i18n.L("security.warn.dryrun_no_data", nil)
	case res.Requests == 0:
		res.Warning = i18n.L("security.warn.dryrun_no_requests", nil)
	case res.OKPct >= 30:
		res.Warning = i18n.L("security.warn.dryrun_risky", map[string]any{"pct": fmt.Sprintf("%.0f", res.OKPct)})
	default:
		res.Warning = i18n.L("security.warn.dryrun_safe", nil)
	}
	return res, nil
}
