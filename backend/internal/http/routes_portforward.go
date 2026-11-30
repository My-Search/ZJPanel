package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	portforwardpanel "zjpanel/backend/internal/portforward/panel"
)

func (s *Server) registerPortForwardRoutes(g *gin.RouterGroup) {
	g.GET("/:id/forwards", func(c *gin.Context) {
		id, ok := portForwardHostID(c)
		if !ok {
			return
		}
		view, err := s.PortForward.List(c.Request.Context(), id)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, view)
	})

	g.POST("/:id/forwards", func(c *gin.Context) {
		id, ok := portForwardHostID(c)
		if !ok {
			return
		}
		var req portforwardpanel.CreateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		item, err := s.PortForward.Create(c.Request.Context(), id, req)
		if err != nil {
			writePortForwardError(c, err)
			return
		}
		s.audit(c, "host.portforward.create", "host="+strconv.Itoa(int(id))+" id="+strconv.Itoa(int(item.ID))+
			" listen="+item.ListenAddr+":"+strconv.Itoa(item.ListenPort)+" target="+item.TargetAddr+":"+strconv.Itoa(item.TargetPort)+
			" riskAck="+strconv.FormatBool(req.RiskAck))
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
	})

	g.PUT("/:id/forwards/:fid", func(c *gin.Context) {
		id, ok := portForwardHostID(c)
		if !ok {
			return
		}
		fid, err := strconv.Atoi(c.Param("fid"))
		if err != nil || fid <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "缺少端口转发 ID"})
			return
		}
		var req portforwardpanel.CreateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		item, err := s.PortForward.Update(c.Request.Context(), id, uint(fid), req)
		if err != nil {
			writePortForwardError(c, err)
			return
		}
		s.audit(c, "host.portforward.update", "host="+strconv.Itoa(int(id))+" id="+strconv.Itoa(fid)+
			" listen="+item.ListenAddr+":"+strconv.Itoa(item.ListenPort)+" target="+item.TargetAddr+":"+strconv.Itoa(item.TargetPort)+
			" riskAck="+strconv.FormatBool(req.RiskAck))
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
	})

	g.POST("/:id/forwards/:fid/toggle", func(c *gin.Context) {
		id, ok := portForwardHostID(c)
		if !ok {
			return
		}
		fid, err := strconv.Atoi(c.Param("fid"))
		if err != nil || fid <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "缺少端口转发 ID"})
			return
		}
		item, err := s.PortForward.Toggle(c.Request.Context(), id, uint(fid))
		if err != nil {
			writePortForwardError(c, err)
			return
		}
		s.audit(c, "host.portforward.toggle", "host="+strconv.Itoa(int(id))+" id="+strconv.Itoa(fid)+
			" enabled="+strconv.FormatBool(item.Enabled))
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
	})

	g.DELETE("/:id/forwards/:fid", func(c *gin.Context) {
		id, ok := portForwardHostID(c)
		if !ok {
			return
		}
		fid, err := strconv.Atoi(c.Param("fid"))
		if err != nil || fid <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "缺少端口转发 ID"})
			return
		}
		if err := s.PortForward.Delete(c.Request.Context(), id, uint(fid)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.portforward.delete", "host="+strconv.Itoa(int(id))+" id="+strconv.Itoa(fid))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	g.POST("/:id/forwards/sync", func(c *gin.Context) {
		id, ok := portForwardHostID(c)
		if !ok {
			return
		}
		if err := s.PortForward.ForceSync(c.Request.Context(), id); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.portforward.sync", "host="+strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

func portForwardHostID(c *gin.Context) (uint, bool) {
	id := idParam(c)
	if id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "主机 ID 不合法"})
		return 0, false
	}
	return id, true
}

func writePortForwardError(c *gin.Context, err error) {
	if errors.Is(err, portforwardpanel.ErrRiskAckRequired) {
		// 412 在 Gin 中与 428 语义接近；这里明确用 428 让前端弹高危确认。
		c.JSON(http.StatusPreconditionRequired, gin.H{"error": err.Error(), "riskAckRequired": true})
		return
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
}
