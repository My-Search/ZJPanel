package panelself

import (
	"errors"
	"strings"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// EffectiveOnPanelHost 判断一台主机是否与面板共用网络命名空间——也就是
// 「内置浏览器可以直接访问它」。判定顺序：
//  1. 内置「本机」恒为真（它就是面板进程所在的机器/容器）；
//  2. 人工覆盖（panel_host_override）优先，给判定不准时留后门；
//  3. 主机地址（含域名解析）命中面板自身地址集合；
//  4. Agent 上报的本机地址集合与面板自身地址集合有交集。
//
// 这一列只回答「是不是同一个网络命名空间」，至于该命名空间是宿主机还是容器，
// 由 Scope.LoopbackIsHost 单独表达，两者组合出 UI/AI 需要的结论。
func EffectiveOnPanelHost(h *model.SshHost, s *Scope) bool {
	if h == nil {
		return false
	}
	if h.Local {
		return true
	}
	switch h.PanelHostOverride {
	case 1:
		return true
	case -1:
		return false
	}
	if s == nil {
		return false
	}
	if s.Matches(h.Host) {
		return true
	}
	for _, addr := range splitNetAddrs(h.NetAddrs) {
		if s.HasHostNetAddr(addr) {
			return true
		}
	}
	return false
}

// BrowserReachable 该主机的本机服务能否用内置浏览器经 127.0.0.1 直接打开：
// 必须与面板同命名空间，且该命名空间就是宿主机（host 网络或直跑）。
func BrowserReachable(h *model.SshHost, s *Scope) bool {
	return EffectiveOnPanelHost(h, s) && s != nil && s.LoopbackIsHost
}

// MarkHost 重算一台主机的派生列（保存主机、Agent hello、人工改判后调用）。
func MarkHost(db *gorm.DB, s *Scope, id uint) error {
	return Recompute(db, s, id)
}

// Recompute 重算派生列 on_panel_host；ids 为空表示全部主机。
// 只在结论变化时写库，避免每次心跳/启动都产生无意义的 UPDATE。
func Recompute(db *gorm.DB, s *Scope, ids ...uint) error {
	if db == nil {
		return nil
	}
	q := db.Select("id", "local", "host", "net_addrs", "panel_host_override", "on_panel_host")
	if len(ids) > 0 {
		q = q.Where("id IN ?", ids)
	}
	var hosts []model.SshHost
	if err := q.Find(&hosts).Error; err != nil {
		return err
	}
	var on, off []uint
	for i := range hosts {
		h := &hosts[i]
		want := EffectiveOnPanelHost(h, s)
		if want == h.OnPanelHost {
			continue
		}
		if want {
			on = append(on, h.ID)
		} else {
			off = append(off, h.ID)
		}
	}
	var errs []error
	if len(on) > 0 {
		if err := db.Model(&model.SshHost{}).Where("id IN ?", on).Update("on_panel_host", true).Error; err != nil {
			errs = append(errs, err)
		}
	}
	if len(off) > 0 {
		if err := db.Model(&model.SshHost{}).Where("id IN ?", off).Update("on_panel_host", false).Error; err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// splitNetAddrs 拆分 Agent 上报的地址串（逗号/空格分隔）。
func splitNetAddrs(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return strings.FieldsFunc(v, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';' || r == '\n' || r == '\t'
	})
}
