package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"zjpanel/backend/internal/edgewaf"
)

func edgeError(c *gin.Context, err error) {
	status, key := http.StatusInternalServerError, "storage"
	switch {
	case errors.Is(err, edgewaf.ErrOffline):
		status, key = 503, "offline"
	case errors.Is(err, edgewaf.ErrPackVersion):
		status, key = 409, "packVersion"
	case errors.Is(err, edgewaf.ErrStale):
		status, key = 409, "stale"
	case errors.Is(err, edgewaf.ErrInvalid):
		status, key = 400, "invalid"
	case errors.Is(err, edgewaf.ErrDeploy):
		status, key = 502, "deploy"
	}
	fail(c, status, "waf.edge."+key, nil)
}
func edgeBody(c *gin.Context, dst any) bool {
	return edgeBodyLimit(c, dst, 1<<20)
}

func edgeBodyLimit(c *gin.Context, dst any, limit int64) bool {
	r := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	r.DisallowUnknownFields()
	if r.Decode(dst) != nil || r.Decode(new(any)) != io.EOF {
		edgeError(c, edgewaf.ErrInvalid)
		return false
	}
	return true
}
func (s *Server) registerEdgeRoutes(g *gin.RouterGroup) {
	m := s.EdgeWAF
	g.Use(func(c *gin.Context) {
		if m == nil {
			edgeError(c, edgewaf.ErrOffline)
			c.Abort()
			return
		}
		c.Next()
	})
	g.GET("/coverage", func(c *gin.Context) {
		result, err := m.Coverage()
		if err != nil {
			edgeError(c, err)
			return
		}
		if s.Logmap != nil && s.Security != nil {
			for _, v := range s.Logmap.SecuritySample() {
				result.LogSamples++
				if s.Security.IsProtectedProxy(v.IP) {
					result.ProxySamples++
				}
			}
		}
		c.JSON(200, result)
	})
	g.GET("/health", func(c *gin.Context) {
		h, err := m.Health()
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(http.StatusOK, h)
	})
	g.GET("/view", func(c *gin.Context) {
		v, err := m.View()
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, v)
	})
	g.GET("/versions/:id", func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 32)
		if err != nil {
			edgeError(c, edgewaf.ErrInvalid)
			return
		}
		cfg, err := m.Version(uint(id))
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, cfg)
	})
	g.POST("/analyze", func(c *gin.Context) {
		var cfg edgewaf.Config
		if !edgeBody(c, &cfg) {
			return
		}
		rows, err := m.Analyze(cfg)
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, rows)
	})
	g.GET("/packs", func(c *gin.Context) {
		packs, err := m.PackList()
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, packs)
	})
	g.POST("/packs", func(c *gin.Context) {
		var req struct {
			Name  string         `json:"name"`
			Rules []edgewaf.Rule `json:"rules"`
		}
		if !edgeBody(c, &req) {
			return
		}
		pack, err := m.NewPackVersion(req.Name, req.Rules)
		if err != nil {
			edgeError(c, err)
			return
		}
		s.audit(c, "waf.edge.pack", fmt.Sprintf("name=%s version=%d", pack.Name, pack.Version))
		c.JSON(200, pack)
	})
	g.POST("/packs/import", func(c *gin.Context) {
		var pack edgewaf.RulePack
		if !edgeBody(c, &pack) {
			return
		}
		saved, err := m.ImportPack(pack)
		if err != nil {
			edgeError(c, err)
			return
		}
		s.audit(c, "waf.edge.pack", fmt.Sprintf("name=%s version=%d imported=true", saved.Name, saved.Version))
		c.JSON(200, saved)
	})
	g.GET("/packs/:name", func(c *gin.Context) {
		versions, err := m.PackVersions(c.Param("name"))
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, versions)
	})
	g.GET("/packs/:name/:version", func(c *gin.Context) {
		version, _ := strconv.Atoi(c.Param("version"))
		pack, err := m.Pack(c.Param("name"), version)
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, pack)
	})
	g.POST("/preview", func(c *gin.Context) {
		var cfg edgewaf.Config
		if !edgeBody(c, &cfg) {
			return
		}
		result, err := m.Preview(cfg, s.Logmap.SecuritySample())
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, result)
	})
	g.PUT("/policy", func(c *gin.Context) {
		var req struct {
			Revision *uint          `json:"revision"`
			Config   edgewaf.Config `json:"config"`
		}
		if !edgeBody(c, &req) {
			return
		}
		if req.Revision == nil {
			edgeError(c, edgewaf.ErrInvalid)
			return
		}
		id, err := m.Publish(*req.Revision, req.Config)
		if err != nil {
			edgeError(c, err)
			return
		}
		s.audit(c, "waf.edge.publish", fmt.Sprintf("revision=%d previous=%d", id, *req.Revision))
		c.JSON(200, gin.H{"revision": id})
	})
	g.GET("/timeline", s.wafTimeline)
	g.GET("/log-counts", s.wafLogCounts)
	g.POST("/simulate", func(c *gin.Context) {
		var input edgewaf.Simulation
		if !edgeBody(c, &input) {
			return
		}
		d, err := m.Simulate(input)
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, d)
	})
	g.POST("/replay", func(c *gin.Context) {
		var input edgewaf.ReplayInput
		// 仅此接口允许最多 16 MiB 正文的 Base64 展开及策略、请求头开销。
		if !edgeBodyLimit(c, &input, 24<<20) {
			return
		}
		result, err := m.Replay(c.Request.Context(), input)
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(http.StatusOK, result)
	})
	g.GET("/events", func(c *gin.Context) {
		days, _ := strconv.Atoi(c.DefaultQuery("days", "1"))
		events, err := m.SearchEvents(edgewaf.EventFilter{RequestID: c.Query("requestId"), Site: c.Query("site"), Review: c.Query("review") == "1", IP: c.Query("ip"), Path: c.Query("path"), Rule: c.Query("rule"), Outcome: c.Query("outcome"), Days: days})
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, events)
	})
	g.PUT("/events/:id/review", func(c *gin.Context) {
		var req struct {
			Reason string `json:"reason"`
		}
		if !edgeBody(c, &req) {
			return
		}
		if err := m.Review(c.Param("id"), req.Reason); err != nil {
			edgeError(c, err)
			return
		}
		s.audit(c, "waf.edge.review", fmt.Sprintf("id=%s marked=%t", c.Param("id"), req.Reason != ""))
		c.JSON(200, gin.H{"ok": true})
	})
	g.GET("/report", func(c *gin.Context) {
		days, _ := strconv.Atoi(c.DefaultQuery("days", "1"))
		r, err := m.Report(c.Query("site"), days)
		if err != nil {
			edgeError(c, err)
			return
		}
		c.JSON(200, r)
	})
}
