package browser

import (
	"context"
	"time"

	"github.com/chromedp/chromedp"
)

// adoptTabs 领养由页面自己打开的新标签页（target=_blank、window.open）。
// 这些目标不在我们的 Tab 表里；看一眼 Chrome 的目标列表，把未知的 page 目标
// 用 WithTargetID 挂到共享浏览器上并登记，Agent 随后就能 snapshot/click。
func (s *Service) adoptTabs() {
	s.mu.Lock()
	if !s.running || s.browserCtx == nil {
		s.mu.Unlock()
		return
	}
	bctx := s.browserCtx
	rootID := s.rootTargetID
	known := make(map[string]bool, len(s.tabs))
	for _, t := range s.tabs {
		known[t.TargetID] = true
	}
	s.mu.Unlock()

	probe, cancelProbe := context.WithTimeout(bctx, 5*time.Second)
	infos, err := chromedp.Targets(probe)
	cancelProbe()
	if err != nil {
		return
	}
	added := false
	for _, info := range infos {
		tid := string(info.TargetID)
		if tid == "" || tid == rootID || known[tid] || string(info.Type) != "page" {
			continue
		}
		tabCtx, tabCancel := chromedp.NewContext(bctx, chromedp.WithTargetID(info.TargetID))
		// target 的读循环绑定在 Run 的 ctx 上，attach 不能使用可取消的派生 ctx。
		if _, err := chromedp.Run(tabCtx, chromedp.Title()); err != nil {
			tabCancel()
			continue
		}

		s.mu.Lock()
		if !s.running {
			s.mu.Unlock()
			tabCancel()
			return
		}
		if len(s.tabs) >= s.cfg.MaxTabs {
			s.mu.Unlock()
			tabCancel()
			continue
		}
		s.seq++
		tab := &Tab{
			ID:        tabID(s.seq),
			TargetID:  tid,
			ctx:       tabCtx,
			cancel:    tabCancel,
			createdAt: time.Now(),
			lastUsed:  time.Now(),
			diag:      newDiagLog(),
			url:       info.URL,
			title:     info.Title,
		}
		s.tabs[tab.ID] = tab
		s.order = append(s.order, tab.ID)
		s.activeID = tab.ID
		s.mu.Unlock()
		added = true

		_ = chromedp.Listen(tabCtx, tab.diag.onEvent)
	}
	if added {
		s.syncMenuBadge()
	}
}
