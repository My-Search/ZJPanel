package httpapi

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/plugin"
)

// 权限确认只挂在登录后的管理界面，不向 plugin_manage、插件 SDK 或公开回调暴露。
func (s *Server) registerPluginPlatform(g *gin.RouterGroup) {
	g.GET("/:id/logs", func(c *gin.Context) { c.JSON(http.StatusOK, s.Plugins.Logs(c.Param("id"))) })
	g.GET("/:id/diagnostics", func(c *gin.Context) {
		rows, err := s.Plugins.Diagnostics(c.Param("id"))
		if err != nil {
			failErr(c, 400, "plugin.admin.error.diagnostics", err)
			return
		}
		c.JSON(http.StatusOK, rows)
	})
	g.GET("/:id/history", func(c *gin.Context) {
		history, err := s.Plugins.History(c.Param("id"))
		if err != nil {
			failErr(c, 400, "plugin.admin.error.history", err)
			return
		}
		c.JSON(http.StatusOK, history)
	})
	g.POST("/:id/rollback", func(c *gin.Context) {
		id := c.Param("id")
		var req struct {
			Revision uint   `json:"revision"`
			Digest   string `json:"digest"`
			Current  string `json:"current"`
		}
		if c.ShouldBindJSON(&req) != nil {
			fail(c, 400, "plugin.admin.error.rollback", nil)
			return
		}
		if err := s.Plugins.Rollback(id, req.Revision, req.Digest, req.Current); err != nil {
			s.audit(c, "plugin.rollback", id+" failed")
			failErr(c, 400, "plugin.admin.error.rollback", err)
			return
		}
		s.audit(c, "plugin.rollback", id+" "+req.Current+" → "+req.Digest)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/:id/policy", func(c *gin.Context) {
		id := c.Param("id")
		var req struct {
			Digest      string                `json:"digest"`
			Scope       *plugin.ResourceScope `json:"scope"`
			AutoRestart *bool                 `json:"autoRestart"`
		}
		if c.ShouldBindJSON(&req) != nil || req.Scope == nil || req.AutoRestart == nil {
			fail(c, 400, "plugin.admin.error.policy", nil)
			return
		}
		if err := s.Plugins.UpdatePolicy(id, req.Digest, *req.Scope, *req.AutoRestart); err != nil {
			s.audit(c, "plugin.policy", id+" failed")
			failErr(c, 400, "plugin.admin.error.policy", err)
			return
		}
		s.audit(c, "plugin.policy", id+" "+req.Digest)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/:id/approval", func(c *gin.Context) {
		id := c.Param("id")
		var req struct {
			Digest string `json:"digest"`
			Revoke bool   `json:"revoke"`
		}
		if c.ShouldBindJSON(&req) != nil || req.Revoke != (req.Digest == "") {
			fail(c, 400, "plugin.admin.error.approval", nil)
			return
		}
		if err := s.Plugins.Approve(id, req.Digest); err != nil {
			failErr(c, 400, "plugin.admin.error.approval", err)
			return
		}
		if req.Revoke {
			s.audit(c, "plugin.revoke", id)
		} else {
			s.audit(c, "plugin.approve", id+" "+req.Digest)
		}
		c.JSON(200, gin.H{"ok": true})
	})
	g.GET("/updates", func(c *gin.Context) {
		updates := s.Plugins.RefreshUpdates(c.Request.Context(), c.Query("refresh") == "1")
		c.JSON(200, gin.H{"updates": updates, "autoUpdate": plugin.AutoUpdateEnabled(s.db)})
	})
	g.GET("/catalog", func(c *gin.Context) {
		if !plugin.CatalogConfigured() {
			c.JSON(200, gin.H{"configured": false})
			return
		}
		entries, err := plugin.Catalog(c.Request.Context())
		if err != nil {
			failErr(c, 400, "plugin.admin.error.catalog", err)
			return
		}
		s.Plugins.CheckUpdates(entries)
		c.JSON(200, gin.H{"configured": true, "entries": entries})
	})
	g.POST("/inspect", func(c *gin.Context) {
		data, _, _, err := pluginPackage(c)
		if err != nil {
			failErr(c, 400, "plugin.admin.error.inspect", err)
			return
		}
		info, err := plugin.Inspect(data)
		if err != nil {
			failErr(c, 400, "plugin.admin.error.inspect", err)
			return
		}
		c.JSON(200, info)
	})
	g.POST("/:id/upgrade", func(c *gin.Context) {
		id := c.Param("id")
		data, source, sourceURL, err := pluginPackage(c)
		if err == nil {
			err = s.Plugins.Upgrade(id, data, c.Query("digest"), source, sourceURL)
		}
		if err != nil {
			s.audit(c, "plugin.upgrade", id+" failed")
			failErr(c, 400, "plugin.admin.error.upgrade", err)
			return
		}
		s.audit(c, "plugin.upgrade", id+" "+source+" "+c.Query("digest"))
		c.JSON(200, gin.H{"ok": true})
	})
	g.POST("/install-catalog", func(c *gin.Context) {
		data, source, _, err := pluginPackage(c)
		if err != nil || source != "catalog" {
			failErr(c, 400, "plugin.admin.error.catalog", err)
			return
		}
		id, err := s.Plugins.InstallReviewed(data, "catalog", c.Query("digest"))
		if err != nil {
			failErr(c, 400, "plugin.admin.error.install_failed", err)
			return
		}
		s.audit(c, "plugin.install", id+" catalog")
		c.JSON(200, gin.H{"id": id, "ok": true})
	})
}

func pluginPackage(c *gin.Context) ([]byte, string, string, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, (32<<20)+(1<<20))
	if c.ContentType() == "multipart/form-data" {
		f, _, err := c.Request.FormFile("file")
		if err != nil {
			return nil, "", "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
		return data, "zip", "", err
	}
	var req struct {
		URL  string `json:"url"`
		ID   string `json:"id"`
		Hash string `json:"sha256"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		return nil, "", "", err
	}
	if req.ID != "" && req.Hash != "" {
		data, err := plugin.DownloadCatalog(c.Request.Context(), req.ID, req.Hash)
		return data, "catalog", "", err
	}
	if req.URL != "" && c.FullPath() != "/api/plugins/install-catalog" {
		data, _, err := plugin.DownloadGitHubZip(req.URL)
		return data, "github", req.URL, err
	}
	return nil, "", "", errors.New("plugin package")
}
