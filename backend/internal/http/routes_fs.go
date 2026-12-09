package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/fsbrowse"
)

// ===================== 面板本机文件浏览（路径选择器） =====================

// registerFsRoutes 通用本机目录浏览 API，供前端文件/路径选择组件使用。
// 只读列目录与文件元信息，不读取文件内容；登录保护，与终端/SFTP 同一威胁模型。
// 远端 Agent 主机的同类能力见 GET /api/hosts/:id/fs/browse。
func (s *Server) registerFsRoutes() {
	g := s.r.Group("/api/fs", s.auth.Require())
	g.GET("/browse", func(c *gin.Context) {
		res, err := fsbrowse.Browse(strings.TrimSpace(c.Query("path")), nil)
		if err != nil {
			failErr(c, http.StatusBadRequest, "core.fs_browse_failed", err)
			return
		}
		c.JSON(http.StatusOK, res)
	})
}
