package logmap

// DefenseCountry 仅查询本地 GeoIP，登录来源不会发送给第三方。
func (s *Service) DefenseCountry(ip string) string { return s.geo.LookupCountry(ip) }
