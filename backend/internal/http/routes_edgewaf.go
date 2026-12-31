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
	case errors.Is(err, edgewaf.ErrBundle):
		status, key = 400, "bundle"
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
	r := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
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
	g.GET("/events", func(c *gin.Context) {
		days, _ := strconv.Atoi(c.DefaultQuery("days", "1"))
		events, err := m.Events(c.Query("site"), c.Query("review") == "1", days)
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
