package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// ===================== 终端常用命令 CRUD =====================

func (s *Server) registerQuickCmdRoutes() {
	g := s.r.Group("/api/quickcmds", s.auth.Require())
	g.GET("", func(c *gin.Context) {
		var list []model.QuickCmd
		s.db.Order("usage DESC, id ASC").Find(&list)
		c.JSON(http.StatusOK, list)
	})
	g.POST("", func(c *gin.Context) {
		var req struct {
			Name    string `json:"name"`
			Command string `json:"command"`
			Color   string `json:"color"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Command == "" {
			fail(c, http.StatusBadRequest, "core.quickcmd_command_required", nil)
			return
		}
		if len(req.Name) > 128 {
			req.Name = req.Name[:128]
		}
		qc := model.QuickCmd{Name: req.Name, Command: req.Command, Color: req.Color}
		if err := s.db.Create(&qc).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "core.quickcmd_create_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "id": qc.ID})
	})
	g.PUT("/cmds/:id", func(c *gin.Context) {
		var req struct {
			Name    string `json:"name"`
			Command string `json:"command"`
			Color   string `json:"color"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Command == "" {
			fail(c, http.StatusBadRequest, "core.quickcmd_command_required", nil)
			return
		}
		qc := model.QuickCmd{ID: idParam(c)}
		if err := s.db.First(&qc, qc.ID).Error; err != nil {
			fail(c, http.StatusBadRequest, "core.quickcmd_not_found", nil)
			return
		}
		qc.Name, qc.Command, qc.Color = req.Name, req.Command, req.Color
		if err := s.db.Save(&qc).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "core.quickcmd_update_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.DELETE("/cmds/:id", func(c *gin.Context) {
		s.db.Delete(&model.QuickCmd{}, idParam(c))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/cmds/:id/use", func(c *gin.Context) {
		res := s.db.Model(&model.QuickCmd{}).Where("id = ?", idParam(c)).
			Update("usage", gorm.Expr("usage + 1"))
		if res.Error != nil {
			failErr(c, http.StatusInternalServerError, "core.quickcmd_record_usage_failed", res.Error)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}
