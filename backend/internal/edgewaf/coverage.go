package edgewaf

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/nginx"
)

// 只汇总当前 Worker、当前版本的检查记录。不可从站点开关或 Nginx 访问量推断实际接入。
type Traffic struct {
	HTTP           int64 `json:"http"`
	HTTPS          int64 `json:"https"`
	HTTP2          int64 `json:"http2"`
	Bodies         int64 `json:"bodies"`
	Inspected      int64 `json:"inspected"`
	HTTP2Inspected int64 `json:"http2Inspected"`
	Rewritten      int64 `json:"rewritten"`
	Skipped        int64 `json:"skipped"`
	Last           int64 `json:"last"`
}

func (s *snapshot) record(q Request, d Decision, at time.Time) {
	if s.traffic == nil {
		s.traffic = map[string]Traffic{}
	}
	v, ok := s.traffic[q.Site]
	if !ok && len(s.traffic) >= 4096 {
		return
	}
	if q.Scheme == "https" {
		v.HTTPS++
	} else {
		v.HTTP++
	}
	h2 := strings.HasPrefix(q.Protocol, "HTTP/2")
	if h2 {
		v.HTTP2++
	}
	if q.IPRewritten {
		v.Rewritten++
	}
	if len(q.Body) > 0 {
		v.Bodies++
	}
	if q.Incomplete || q.BodySkipped || d.Event.Partial {
		v.Skipped++
	} else if d.BodyInspected {
		v.Inspected++
		if h2 {
			v.HTTP2Inspected++
		}
	}
	v.Last = at.Unix()
	s.traffic[q.Site] = v
}

type SiteCoverage struct {
	nginx.SiteFileState
	Traffic
	Mode       string `json:"mode"`
	Inspection string `json:"inspection"`
	Routes     int    `json:"routes"`
	Include    string `json:"include"`
}

type Coverage struct {
	Health
	LogSamples   int            `json:"logSamples"`
	ProxySamples int            `json:"proxySamples"`
	SampleError  bool           `json:"sampleError"`
	Unconfirmed  int64          `json:"unconfirmed"`
	Sites        []SiteCoverage `json:"sites"`
}

// 只核对面板生成的标准指令，不声称能解释任意自定义 Nginx 配置。按 server_name
// 分段核对，不能用一个块里的重复引用抵消另一个块的缺失，也不能误把混合站点当成面板。
func includeState(path, prefix string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return "unknown"
	}
	f, err := os.Open(path)
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		return "unknown"
	}
	expected := strings.TrimSpace(nginx.SecurityIncludeLine(prefix))
	panel := strings.TrimSpace(nginx.PanelSecurityIncludeLine(prefix))
	var servers, names, found, excluded int
	var referenced bool
	for line := range strings.SplitSeq(string(raw), "\n") {
		code, _, _ := strings.Cut(line, "#")
		code = strings.TrimSpace(code)
		switch {
		case code == "server {" || code == "server{":
			servers++
		case strings.HasPrefix(code, "server_name ") || strings.HasPrefix(code, "server_name\t"):
			names++
			referenced = false
		case code == expected || code == panel:
			if names == 0 || referenced {
				return "partial"
			}
			referenced = true
			if code == panel {
				excluded++
			} else {
				found++
			}
		}
	}
	switch {
	case names == 0:
		return "unknown"
	case servers != 0 && servers != names:
		return "partial"
	case excluded == names:
		return "panel"
	case found == 0 && excluded == 0:
		return "missing"
	case found != names:
		return "partial"
	default:
		return "present"
	}
}

// 业务站点列表还要包括只存在于 sites-enabled 的自管配置，不能只看面板创建的文件。
func (m *Manager) siteStates() []nginx.SiteFileState {
	sites := m.ng.ListSiteStates()
	known := make(map[string]bool, len(sites))
	for _, site := range sites {
		known[site.Domain] = true
	}
	entries, _ := os.ReadDir(m.ng.SitesEnabledDir())
	for _, f := range entries {
		domain, conf := strings.CutSuffix(f.Name(), ".conf")
		if !conf || f.IsDir() || known[domain] || strings.HasSuffix(domain, "_maintenance") {
			continue
		}
		sites = append(sites, nginx.SiteFileState{Domain: domain, Enabled: true})
	}
	return sites
}

func (m *Manager) Coverage() (Coverage, error) {
	id, c, err := m.current()
	if err != nil {
		return Coverage{}, err
	}
	result := Coverage{Health: m.health(id, c), Sites: []SiteCoverage{}}
	var seen map[string]Traffic
	if result.Ready && result.Active {
		data, err := command(m.cfg.WAFSocket, "coverage "+strconv.FormatUint(uint64(id), 10), time.Second)
		result.SampleError = err != nil || json.Unmarshal([]byte(data), &seen) != nil
	}
	if id != 0 && result.Active {
		// 给异步回执留出时间，旧版本的未确认记录不归因到新版本。
		now := time.Now()
		if err := m.db.Model(&Event{}).Where("revision = ? AND outcome = ? AND time BETWEEN ? AND ?", id, "requested", now.Add(-24*time.Hour), now.Add(-30*time.Second)).Count(&result.Unconfirmed).Error; err != nil {
			return Coverage{}, err
		}
	}
	routes := make(map[string]int)
	for _, r := range c.Routes {
		routes[r.Site]++
	}
	for _, s := range m.siteStates() {
		domain := strings.ToLower(s.Domain)
		name := c.Default
		if n := c.Sites[domain]; n != "" {
			name = n
		}
		state := "disabled"
		if s.Enabled {
			state = includeState(m.ng.EnabledPath(s.Domain), m.cfg.NginxPrefix)
		}
		p := c.Profiles[name]
		result.Sites = append(result.Sites, SiteCoverage{
			SiteFileState: s, Traffic: seen[domain], Mode: p.Mode,
			Inspection: p.Inspection, Routes: routes[domain], Include: state,
		})
	}
	return result, nil
}
