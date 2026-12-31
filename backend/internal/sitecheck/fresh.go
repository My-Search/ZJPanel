package sitecheck

import (
	"net/http"

	"zjpanel/backend/internal/model"
)

// TestFresh 用独立连接池做一次业务核验。防火墙变更后既有连接可能仍然可用，
// 因此既不能复用周期探测的连接，也不能关闭其他站点正在使用的连接池。
func (s *Service) TestFresh(site model.Site, cfg model.SiteCheckConfig) Result {
	probe := &Service{settings: s.settingsSnapshot()}
	res := probe.Test(site, cfg)
	probe.transports.Range(func(_, value any) bool {
		value.(*http.Transport).CloseIdleConnections()
		return true
	})
	return res
}
