package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

// registerHostTransferRoutes 主机间文件传输：业务 API（登录保护）+ Agent 数据面（ticket 头鉴权）。
func (s *Server) registerHostTransferRoutes() {
	g := s.r.Group("/api/host-transfers", s.auth.Require())

	g.POST("", func(c *gin.Context) {
		var req struct {
			SourceHostID uint   `json:"sourceHostId"`
			TargetHostID uint   `json:"targetHostId"`
			SourcePath   string `json:"sourcePath"`
			TargetPath   string `json:"targetPath"`
			Overwrite    bool   `json:"overwrite"`
			SourceIsDir  bool   `json:"sourceIsDir"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		job, err := s.Agent.StartTransfer(req.SourceHostID, req.TargetHostID, req.SourcePath, req.TargetPath, req.Overwrite, req.SourceIsDir)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.transfer.start", fmt.Sprintf("%d:%s -> %d:%s", req.SourceHostID, req.SourcePath, req.TargetHostID, req.TargetPath))
		c.JSON(http.StatusOK, gin.H{"ok": true, "transfer": job})
	})

	g.GET("", func(c *gin.Context) {
		limit := 50
		if v := c.Query("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				limit = n
			}
		}
		c.JSON(http.StatusOK, gin.H{"transfers": s.Agent.ListTransfers(limit)})
	})

	g.GET("/:id", func(c *gin.Context) {
		id := idParam(c)
		job, err := s.Agent.GetTransfer(id)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "传输任务不存在"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"transfer": job})
	})

	g.POST("/:id/cancel", func(c *gin.Context) {
		if err := s.Agent.CancelTransfer(idParam(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.transfer.cancel", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// Agent 数据面：ticket 在 X-Transfer-Ticket 头，无 session/cookie。
	s.r.POST("/api/agent/transfer/source", func(c *gin.Context) {
		s.Agent.TransferSource(c.Writer, c.Request)
	})
	s.r.GET("/api/agent/transfer/sink", func(c *gin.Context) {
		s.Agent.TransferSink(c.Writer, c.Request)
	})
}
