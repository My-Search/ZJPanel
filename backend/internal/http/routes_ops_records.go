package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

func (s *Server) registerOpsRecords(g *gin.RouterGroup) {
	g.GET("/records/:kind", func(c *gin.Context) {
		var query struct {
			Session  uint `form:"sessionId"`
			Incident uint `form:"incidentId"`
			Before   uint `form:"before"`
		}
		if c.ShouldBindQuery(&query) != nil {
			fail(c, http.StatusBadRequest, "opsagent.ops.invalid", nil)
			return
		}
		rows, err := s.OpsAgent.Records(c.Param("kind"), query.Session, query.Incident, query.Before)
		if err != nil {
			fail(c, http.StatusBadRequest, "opsagent.ops.load", nil)
			return
		}
		response := gin.H{"items": rows}
		if c.Param("kind") == "signals" && query.Before == 0 {
			report, err := s.OpsAgent.IncidentReport(query.Incident)
			if err != nil {
				fail(c, http.StatusInternalServerError, "opsagent.ops.load", nil)
				return
			}
			response["report"] = report
		}
		c.JSON(http.StatusOK, response)
	})
	g.POST("/changes/:id/restore", func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		var req struct {
			ChangeID uint `json:"changeId"`
		}
		if err != nil || id == 0 || c.ShouldBindJSON(&req) != nil || req.ChangeID != uint(id) {
			fail(c, http.StatusBadRequest, "opsagent.ops.invalid", nil)
			return
		}
		err = s.OpsAgent.RestoreChange(c.Request.Context(), uint(id))
		s.audit(c, "opsagent.change.restore", fmt.Sprintf("change=%d ok=%t", id, err == nil))
		if err != nil {
			fail(c, http.StatusConflict, "opsagent.ops.restore_failed", nil)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.PUT("/incidents/:id/review", func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		var req struct {
			Review  *string `json:"review"`
			Days    int     `json:"days"`
			Resolve bool    `json:"resolve"`
		}
		if err != nil || id == 0 || c.ShouldBindJSON(&req) != nil || req.Review == nil || s.OpsAgent.ReviewIncident(uint(id), *req.Review, req.Days, req.Resolve) != nil {
			fail(c, http.StatusBadRequest, "opsagent.ops.invalid", nil)
			return
		}
		s.audit(c, "opsagent.incident.review", fmt.Sprintf("incident=%d resolve=%t", id, req.Resolve))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}
