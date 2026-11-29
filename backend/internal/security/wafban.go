package security

import (
	"log/slog"
	"strings"
	"time"
)

// BanRequest 规则引擎（WAF）批量封禁请求。
type BanRequest struct {
	IP      string
	Minutes int // <=0 视为永久（WAF 阶梯封禁不会传永久）
	Reason  string
}

// BanAuto 批量下发自动封禁。
//
// 与逐条 BlockIP 的区别：同一批只在最后保存一次策略、触发一次 nginx reload。
// 攻击期间一条命中一次 reload 会把 nginx 自己拖垮，这也是这里必须批量的原因。
// 合并规则：同一 IP 已有更长剩余封禁则跳过，否则延长到期时间并刷新原因。
func (s *Service) BanAuto(reqs []BanRequest) (int, error) {
	if len(reqs) == 0 {
		return 0, nil
	}
	now := time.Now()
	s.polMu.Lock()
	// 自动封禁的唯一开关：WAF 与扫描/爆破检测都走这里，policy.autoBan 关闭时一律拒绝。
	if s.pol == nil || !s.pol.AutoBan {
		s.polMu.Unlock()
		return 0, nil
	}
	wl := append([]string(nil), s.pol.Whitelist...)
	exists := map[string]int{}
	for i, b := range s.pol.BlockIPs {
		exists[b.Value] = i
	}
	added := 0
	changed := false
	skippedProtected := 0
	for _, r := range reqs {
		ip := strings.TrimSpace(r.IP)
		if ip == "" || ipInList(ip, wl) {
			continue
		}
		if err := validIPOrCIDR(ip); err != nil {
			continue
		}
		// CDN/反代节点地址永远不自动封：realip 未生效时日志里全是 CF 边缘 IP，
		// 写进 geo 会在下一次 reload 后切断所有 CF 站点。人工封禁不受此限制。
		if s.isProtectedProxy(ip) {
			skippedProtected++
			continue
		}
		var until time.Time
		if r.Minutes > 0 {
			until = now.Add(time.Duration(r.Minutes) * time.Minute)
		}
		if idx, ok := exists[ip]; ok {
			old := s.pol.BlockIPs[idx]
			if old.Until.IsZero() {
				continue // 已有人工永久封禁，自动封禁不能把它缩短成临时封禁
			}
			if until.IsZero() || old.Until.After(until) {
				continue // 已有更长的封禁，不用改
			}
			s.pol.BlockIPs[idx].Until = until
			s.pol.BlockIPs[idx].Reason = r.Reason
			changed = true
			continue
		}
		s.pol.BlockIPs = append(s.pol.BlockIPs, Block{
			Value: ip, Until: until, Reason: r.Reason, CreatedAt: now, Auto: true,
		})
		exists[ip] = len(s.pol.BlockIPs) - 1
		added++
		changed = true
	}
	warnProtected := false
	if skippedProtected > 0 && now.Sub(s.protectWarnAt) > 10*time.Minute {
		s.protectWarnAt = now
		warnProtected = true
	}
	if !changed {
		s.polMu.Unlock()
		if warnProtected {
			slog.Warn("已拒绝自动封禁 CDN/反代节点地址：请检查真实 IP 还原是否生效",
				"count", skippedProtected)
		}
		return 0, nil
	}
	p := *s.pol
	p.UpdatedAt = now
	s.polMu.Unlock()

	if warnProtected {
		slog.Warn("已拒绝自动封禁 CDN/反代节点地址：请检查真实 IP 还原是否生效",
			"count", skippedProtected)
	}
	if err := s.savePolicy(&p); err != nil {
		return added, err
	}
	_, err := s.applyPolicy()
	return added, err
}
