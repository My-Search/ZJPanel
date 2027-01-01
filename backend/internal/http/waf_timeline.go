package httpapi

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/waf"
)

// 只读投影，保留三类证据各自的实际处置语义。不根据 IP + 时间猜测同一请求。
type timelineRow struct {
	Source     string    `json:"source"`
	RequestID  string    `json:"requestId,omitempty"`
	At         time.Time `json:"time"`
	Site       string    `json:"site"`
	IP         string    `json:"ip"`
	Method     string    `json:"method,omitempty"`
	Path       string    `json:"path"`
	Rule       string    `json:"rule"`
	Reason     string    `json:"reason"`
	Revision   uint      `json:"revision,omitempty"`
	Location   string    `json:"location,omitempty"`
	Param      string    `json:"param,omitempty"`
	Confidence string    `json:"confidence,omitempty"`
	Severity   string    `json:"severity,omitempty"`
	Action     string    `json:"action,omitempty"`
	Outcome    string    `json:"outcome"`
	Count      int       `json:"count"`
	BanSite    string    `json:"banSite,omitempty"`
}

func (s *Server) wafTimeline(c *gin.Context) {
	days, _ := strconv.Atoi(c.DefaultQuery("days", "1"))
	f := edgewaf.EventFilter{
		Site: c.Query("site"), IP: c.Query("ip"), Path: c.Query("path"),
		RequestID: c.Query("requestId"), Rule: c.Query("rule"), Days: days,
	}
	events, err := s.EdgeWAF.SearchEvents(f)
	if err != nil {
		edgeError(c, err)
		return
	}
	rows := make([]timelineRow, 0, len(events))
	for _, e := range events {
		rule := e.RuleIDs
		if e.Custom != "" {
			rule = e.CustomLabel()
		}
		rows = append(rows, timelineRow{
			Source: "edge", At: e.Time, Site: e.Site, IP: e.IP, Method: e.Method, Path: e.Path,
			RequestID: e.RequestID, Rule: rule, Reason: e.Reason, Severity: e.Severity,
			Revision: e.Revision, Location: e.Location, Param: e.Param, Confidence: e.Confidence,
			Action: e.Action, Outcome: e.Outcome, Count: 1,
		})
	}
	since := time.Now().AddDate(0, 0, -days).Truncate(time.Minute)
	if s.WAF != nil {
		hits := s.WAF.Hits(waf.HitFilter{
			IP: f.IP, Site: f.Site, RequestID: f.RequestID, Path: f.Path, RuleID: f.Rule, Since: since, Limit: 300,
		})
		for _, h := range localizeWafHits(hits, localeOf(c)) {
			rule := h.RuleID
			if h.Detector > 0 {
				rule = strconv.Itoa(h.Detector)
			}
			rows = append(rows, timelineRow{
				Source: "log", At: h.Time, Site: h.Site, IP: h.IP, Method: h.Method, Path: h.Path,
				RequestID: h.RequestID, Rule: rule, Reason: h.RuleName, Severity: h.Severity,
				Revision: h.Revision, Location: h.Location, Param: h.Param, Confidence: h.Confidence,
				Action: h.Action, Outcome: h.Outcome, Count: h.Count, BanSite: h.BanSite,
			})
		}
	}
	if s.Security != nil && f.RequestID == "" {
		events := s.Security.RecentEvents(200)
		localized := localizeSecurityEvents(events, localeOf(c))
		for i, e := range events {
			path, _, _ := strings.Cut(e.Path, "?")
			rule := strings.TrimPrefix(securityKindKey(e.Kind), "security.kind.")
			if e.Time.Before(since) || f.Site != "" && f.Site != e.Site || f.IP != "" && f.IP != e.IP ||
				!strings.Contains(path, f.Path) || f.Rule != "" && f.Rule != rule && f.Rule != localized[i].Kind {
				continue
			}
			rows = append(rows, timelineRow{
				Source: "behavior", At: e.Time, Site: e.Site, IP: e.IP, Path: path, Rule: rule,
				Reason: localized[i].Kind, Severity: e.Severity, Count: e.Count, Outcome: "alert",
			})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
	c.JSON(200, rows[:min(len(rows), 300)])
}

// wafLogCounts 返回「防护日志」下拉各入口默认视图（近 1 天、全部站点）的日志条数：
// timeline = 事件时间线三类来源合计，edge = 实时防护日志（EdgeWAF 事件）条数。
func (s *Server) wafLogCounts(c *gin.Context) {
	since := time.Now().AddDate(0, 0, -1).Truncate(time.Minute)
	edge, err := s.EdgeWAF.CountEvents(edgewaf.EventFilter{Days: 1})
	if err != nil {
		edgeError(c, err)
		return
	}
	var logs int64
	if s.WAF != nil {
		logs, err = s.WAF.CountHits(waf.HitFilter{Since: since})
		if err != nil {
			edgeError(c, err)
			return
		}
	}
	var behavior int64
	if s.Security != nil {
		for _, e := range s.Security.RecentEvents(200) {
			if !e.Time.Before(since) {
				behavior++
			}
		}
	}
	c.JSON(200, gin.H{"timeline": edge + logs + behavior, "edge": edge})
}
