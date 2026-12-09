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
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		job, err := s.Agent.StartTransfer(req.SourceHostID, req.TargetHostID, req.SourcePath, req.TargetPath, req.Overwrite, req.SourceIsDir)
		if err != nil {
			failErr(c, http.StatusBadRequest, "network.transfer_start_failed", err)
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
			fail(c, http.StatusNotFound, "network.transfer_not_found", gin.H{"id": id})
			return
		}
		c.JSON(http.StatusOK, gin.H{"transfer": job})
	})

	g.POST("/:id/cancel", func(c *gin.Context) {
		if err := s.Agent.CancelTransfer(idParam(c)); err != nil {
			failErr(c, http.StatusBadRequest, "network.transfer_cancel_failed", err)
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
