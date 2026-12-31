package httpapi

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/compose"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/logretention"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/paneltz"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/terminal"
)

// RegisterRoutes 模块路由装配（boot 在注入全部服务后调用一次）。
func (s *Server) RegisterRoutes() {
	s.registerNginxRoutes()
	s.registerSiteRoutes()
	s.registerSiteCheckRoutes()
	s.registerComposeRoutes()
	s.registerSshRoutes()
	s.registerHostRoutes()
	s.registerHostTransferRoutes()
	s.registerMeshRoutes()
	s.registerAgentRelayRoutes()
	s.registerTerminalRoutes()
	s.registerSftpRoutes()
	s.registerFsRoutes()
	s.registerQuickCmdRoutes()
	s.registerDockerRoutes()
	s.registerSettingsRoutes()
	s.registerMetricsRoutes()
	s.registerLogmapRoutes()
	s.registerSecurityRoutes()
	s.registerWafRoutes()
	s.registerCertRoutes()
	s.registerMCPRoutes()
	s.registerUpdateRoutes()
	s.registerPluginRoutes()
	s.registerNotifyRoutes()
	s.registerBackupRoutes()
	s.registerOpsAgentRoutes()
	s.registerMCPTools()
	s.registerWSRoutes()
	s.registerMaintenanceRoute()
}

// ===================== Nginx =====================

func (s *Server) registerNginxRoutes() {
	g := s.r.Group("/api/nginx", s.auth.Require())
	g.GET("/files", func(c *gin.Context) {
		nodes, err := s.Nginx.ListTree(c.Query("root"), c.Query("path"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "nginx.list_tree_failed", err)
			return
		}
		c.JSON(http.StatusOK, nodes)
	})
	g.GET("/file", func(c *gin.Context) {
		content, err := s.Nginx.ReadFile(c.Query("root"), c.Query("path"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "nginx.read_file_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"content": content})
	})
	g.PUT("/file", func(c *gin.Context) {
		var req struct{ Root, Path, Content string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		var out string
		var err error
		if req.Root == "nginx" {
			out, err = s.Nginx.SaveAndReload(req.Root, req.Path, req.Content) // conf：测试→重载→失败回滚
		} else {
			err = s.Nginx.WriteFile(req.Root, req.Path, req.Content) // html 等静态文件直接写
		}
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "nginx.file_save_failed", nil, gin.H{"output": out}, err)
			return
		}
		s.audit(c, "nginx.file.save", req.Root+":"+req.Path)
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": out})
	})
	g.POST("/test", func(c *gin.Context) {
		out, err := s.Nginx.TestConfig()
		resp := gin.H{"ok": err == nil, "output": out}
		if err != nil {
			resp["error"] = i18n.LocalizeDetail(localeOf(c), i18n.Wrap(err, "nginx.test_failed", nil))
		}
		c.JSON(http.StatusOK, resp)
	})
	g.POST("/reload", func(c *gin.Context) {
		out, err := s.Nginx.Reload()
		resp := gin.H{"ok": err == nil, "output": out}
		if err != nil {
			resp["error"] = i18n.LocalizeDetail(localeOf(c), i18n.Wrap(err, "nginx.reload_failed", nil))
		}
		s.audit(c, "nginx.reload", "")
		c.JSON(http.StatusOK, resp)
	})
	g.POST("/restart", func(c *gin.Context) {
		out, err := s.Nginx.Restart()
		resp := gin.H{"ok": err == nil, "output": out}
		if err != nil {
			resp["error"] = i18n.LocalizeDetail(localeOf(c), i18n.Wrap(err, "nginx.restart_failed", nil))
		}
		c.JSON(http.StatusOK, resp)
	})
	g.GET("/status", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"running": s.Nginx.Running()})
	})
}

// ===================== 站点 =====================

func (s *Server) registerSiteRoutes() {
	g := s.r.Group("/api/sites", s.auth.Require())
	g.GET("", func(c *gin.Context) {
		list, err := s.Sites.List()
		if err != nil {
			failErr(c, http.StatusInternalServerError, "sites.list_failed", err)
			return
		}
		states := map[string]nginx.SiteFileState{}
		for _, st := range s.Nginx.ListSiteStates() {
			states[st.Domain] = st
		}
		checks := s.Check.All()
		summaries := s.Check.Summaries()
		defaultSummary := s.Check.DefaultSummary()
		// 停用应用：其关联网站掉线属人工关停，前端展示「停用」而不是故障。
		var disabledProjectIDs []uint
		_ = s.db.Model(&model.ComposeProject{}).Where("disabled = ?", true).Pluck("id", &disabledProjectIDs).Error
		disabled := make(map[uint]bool, len(disabledProjectIDs))
		for _, id := range disabledProjectIDs {
			disabled[id] = true
		}
		items := []map[string]any{}
		for _, it := range list {
			isDisabled := it.ComposeProjectID != nil && disabled[*it.ComposeProjectID]
			m := map[string]any{
				"id": it.ID, "domain": it.Domain, "type": it.Type, "upstream": it.Upstream,
				"root": it.Root, "ssl": it.SSL, "advanced": it.Advanced,
				"sslCertPath": it.SSLCertPath, "sslKeyPath": it.SSLKeyPath,
				"maintenance": it.Maintenance, "remark": it.Remark,
				"composeProjectId": it.ComposeProjectID, "composeFile": it.ComposeFile, "certTaskId": it.CertTaskID,
				"disabled": isDisabled, "createdAt": it.CreatedAt,
			}
			if st, ok := states[it.Domain]; ok {
				m["enabled"], m["maintenanceFile"] = st.Enabled, st.Maintenance
			}
			sum, ok := summaries[it.ID]
			if !ok {
				sum = defaultSummary
			}
			if st, ok := states[it.Domain]; ok && (!st.Enabled || st.Maintenance) {
				sum.Enabled = false
			}
			m["checkEnabled"], m["checkIntervalSec"] = sum.Enabled, sum.IntervalSec
			if info, ok := checks[it.Domain]; ok {
				m["check"] = info
			} else if it.CheckStatus != "" {
				// 进程重启/探测尚未覆盖：回退到落库的上次结果，避免列表一片「检测中」
				chk := map[string]any{
					"domain": it.Domain, "status": it.CheckStatus, "code": it.CheckCode,
					"latencyMs": it.CheckLatencyMs,
					"error":     it.CheckError, "errorType": it.CheckErrorType,
				}
				// 0 是升级前旧行的零值（未记录证书天数），不要当成「今天到期」展示。
				if it.SSL && it.CheckCertDays != 0 {
					chk["certDaysLeft"] = it.CheckCertDays
				}
				if it.CheckedAt != nil {
					chk["checkedAt"] = *it.CheckedAt
				}
				m["check"] = chk
			}
			items = append(items, m)
		}
		c.JSON(http.StatusOK, items)
	})
	g.POST("", func(c *gin.Context) {
		var req site.SaveReq
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		siteRec, err := s.Sites.Create(req)
		if err != nil {
			failErr(c, http.StatusBadRequest, "sites.create_failed", err)
			return
		}
		s.audit(c, "site.create", req.Domain)
		c.JSON(http.StatusOK, siteRec)
	})
	g.PUT("/:id", func(c *gin.Context) {
		var req site.SaveReq
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		siteRec, err := s.Sites.Update(idParam(c), req)
		if err != nil {
			failErr(c, http.StatusBadRequest, "sites.update_failed", err)
			return
		}
		s.audit(c, "site.update", req.Domain)
		c.JSON(http.StatusOK, siteRec)
	})
	g.DELETE("/:id", func(c *gin.Context) {
		if err := s.Sites.Delete(idParam(c)); err != nil {
			failErr(c, http.StatusBadRequest, "sites.delete_failed", err)
			return
		}
		s.audit(c, "site.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/:id/state", func(c *gin.Context) {
		var req struct{ State string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := s.Sites.SetState(idParam(c), req.State); err != nil {
			failErr(c, http.StatusBadRequest, "sites.set_state_failed", err)
			return
		}
		s.audit(c, "site.state", c.Param("id")+"→"+req.State)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.GET("/:id/conf", func(c *gin.Context) {
		content, err := s.Sites.GetConf(idParam(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "sites.get_conf_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"content": content})
	})
	g.PUT("/:id/conf", func(c *gin.Context) {
		var req struct{ Content string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := s.Sites.SaveConf(idParam(c), req.Content); err != nil {
			failErr(c, http.StatusBadRequest, "sites.save_conf_failed", err)
			return
		}
		s.audit(c, "site.conf.save", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/:id/advanced", func(c *gin.Context) {
		var req struct{ Advanced bool }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := s.Sites.SetAdvanced(idParam(c), req.Advanced); err != nil {
			failErr(c, http.StatusBadRequest, "sites.set_advanced_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 全局维护页模板
	g.GET("/maintenance-template", func(c *gin.Context) {
		tpl, err := site.GlobalMaintenanceTemplate(s.cfg)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "sites.maintenance_template_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"content": tpl})
	})
	g.PUT("/maintenance-template", func(c *gin.Context) {
		var req struct{ Content string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := site.SaveGlobalMaintenanceTemplate(s.cfg, req.Content); err != nil {
			failErr(c, http.StatusInternalServerError, "sites.save_maintenance_template_failed", err)
			return
		}
		s.audit(c, "maintenance.template.save", "")
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

// ===================== Compose =====================

func (s *Server) registerComposeRoutes() {
	g := s.r.Group("/api/compose", s.auth.Require())
	// 文件夹选择组件：浏览目录（导入向导）
	g.GET("/browse", func(c *gin.Context) {
		res, err := s.Compose.BrowseDir(c.Query("path"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.browse_failed", err)
			return
		}
		c.JSON(http.StatusOK, res)
	})
	// 解析指定目录的 compose 文件（含 zjpanel.json 声明，供向导「按声明恢复」）。
	// files = 全部文件明细（一级在前），services/primaryFile 保留给旧调用方。
	g.GET("/parse", func(c *gin.Context) {
		files, name, decl, err := s.Compose.ParseDirWithDecl(c.Query("dir"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.parse_failed", err)
			return
		}
		services := []compose.ServiceInfo{}
		primaryFile := ""
		if len(files) > 0 {
			services, primaryFile = files[0].Services, files[0].File
		}
		c.JSON(http.StatusOK, gin.H{
			"services": services, "name": name, "decl": decl,
			"files": files, "primaryFile": primaryFile,
		})
	})
	g.GET("/scan", func(c *gin.Context) {
		list, err := s.Compose.SyncDB()
		if err != nil {
			failErr(c, http.StatusInternalServerError, "compose.scan_failed", err)
			return
		}
		c.JSON(http.StatusOK, list)
	})
	g.GET("/projects", func(c *gin.Context) {
		list, err := s.Compose.ListProjects()
		if err != nil {
			failErr(c, http.StatusInternalServerError, "compose.list_projects_failed", err)
			return
		}
		c.JSON(http.StatusOK, list)
	})
	g.POST("/import", func(c *gin.Context) {
		var req struct {
			Dir, File, Service, Port, Domain string
			SSL                              bool
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		siteRec, err := s.Compose.Import(req.Dir, req.File, req.Service, req.Port, req.Domain, req.SSL)
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.import_failed", err)
			return
		}
		target := req.Dir
		if req.File != "" {
			target += " / " + req.File
		}
		s.audit(c, "compose.import", req.Domain+" ← "+target)
		c.JSON(http.StatusOK, siteRec)
	})
	// 按目录下的 zjpanel.json 恢复站点（删除/迁移后重新导入；不覆盖声明）
	g.POST("/import-decl", func(c *gin.Context) {
		var req struct{ Dir string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		created, updated, err := s.Compose.ImportDecl(req.Dir)
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.import_decl_failed", err)
			return
		}
		s.audit(c, "compose.import-decl", i18n.L("audit.compose_import", map[string]any{
			"dir": req.Dir, "created": created, "updated": updated,
		}))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "created": created, "updated": updated,
			"message": i18n.T(localeOf(c), "compose.import_decl_done", map[string]any{
				"created": created, "updated": updated,
			}),
		})
	})
	// 关联已有网站：列出面板中尚无 compose 归属的站点，按端口/静态目录判定疑似并置顶。
	// 用于「先建了站点、后导入应用」的场景，避免删站重建。
	g.GET("/:id/adoptable", func(c *gin.Context) {
		list, err := s.Compose.AdoptCandidates(idParam(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.adoptable_failed", err)
			return
		}
		// 附带本项目端口建议（哪些发布端口还没有网站），新建网站时可直接点选
		suggestions, _ := s.Compose.PortSuggestions(idParam(c))
		if suggestions == nil {
			suggestions = []compose.PortSuggestion{}
		}
		c.JSON(http.StatusOK, gin.H{"sites": list, "ports": suggestions})
	})
	// 关联已有网站：只补 compose 归属并写回 zjpanel.json，不改反代目标/SSL/维护状态。
	g.POST("/:id/adopt", func(c *gin.Context) {
		var req struct {
			SiteIDs []uint `json:"siteIds"`
			File    string `json:"file"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		adopted, skipped, err := s.Compose.Adopt(idParam(c), req.SiteIDs, req.File)
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "compose.adopt_failed", nil, gin.H{"adopted": adopted, "skipped": skipped}, err)
			return
		}
		s.audit(c, "compose.adopt", i18n.L("audit.compose_adopt", map[string]any{
			"id": c.Param("id"), "n": adopted,
		}))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "adopted": adopted, "skipped": skipped,
			"message": i18n.T(localeOf(c), "compose.adopt_done", map[string]any{"n": adopted}),
		})
	})
	// 取消关联：站点保留（nginx 配置与运行状态不动），仅清空 compose 归属并回写 zjpanel.json。
	g.POST("/:id/unlink", func(c *gin.Context) {
		var req struct {
			SiteIDs []uint `json:"siteIds"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		unlinked, skipped, err := s.Compose.Unlink(idParam(c), req.SiteIDs)
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "compose.unlink_failed", nil, gin.H{"unlinked": unlinked, "skipped": skipped}, err)
			return
		}
		s.audit(c, "compose.unlink", i18n.L("audit.compose_unlink", map[string]any{
			"id": c.Param("id"), "n": unlinked,
		}))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "unlinked": unlinked, "skipped": skipped,
			"message": i18n.T(localeOf(c), "compose.unlink_done", map[string]any{"n": unlinked}),
		})
	})
	// 应用运维状态：正常/停用。停用只是状态标记（不碰容器，也不影响网站通知与安全判定）。
	g.POST("/:id/disabled", func(c *gin.Context) {
		var req struct{ Value bool }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := s.Compose.SetDisabled(idParam(c), req.Value); err != nil {
			failErr(c, http.StatusBadRequest, "compose.set_disabled_failed", err)
			return
		}
		s.audit(c, "compose.disabled", fmt.Sprintf("%s=%v", c.Param("id"), req.Value))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 「一切安好？」：按容器实际状态批量修正应用停用标记——
	// 应用下没有运行中的容器（含没有容器）标记停用，有容器在运行的应用恢复 normal。
	// 只改状态标记，不碰容器与配置，也不影响网站状态通知（网站掉线/恢复仍按状态变化通知）。
	// 返回发生变化的应用与方向（正常→停用 / 停用→正常），无变化的应用不返回。
	g.POST("/all-good", func(c *gin.Context) {
		res, err := s.Compose.ReconcileAllGood()
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.allgood_failed", err)
			return
		}
		unchanged := res.Apps - len(res.Changes)
		if unchanged < 0 {
			unchanged = 0
		}
		msg := i18n.T(localeOf(c), "compose.allgood_unchanged", map[string]any{
			"apps": res.Apps, "containers": res.CheckedContainers, "unchanged": unchanged,
		})
		if len(res.Changes) > 0 {
			msg = i18n.T(localeOf(c), "compose.allgood_changed", map[string]any{
				"apps": res.Apps, "containers": res.CheckedContainers, "changed": len(res.Changes),
				"n2d": res.NormalToDisabled, "d2n": res.DisabledToNormal,
			})
		}
		s.audit(c, "compose.all-good", fmt.Sprintf("apps=%d containers=%d changes=%d", res.Apps, res.CheckedContainers, len(res.Changes)))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "apps": res.Apps, "checkedContainers": res.CheckedContainers,
			"normalToDisabled": res.NormalToDisabled, "disabledToNormal": res.DisabledToNormal,
			"changes": res.Changes, "message": msg,
		})
	})
	g.POST("/:id/action", func(c *gin.Context) {
		var req struct{ Action, File string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		// 异步启动：立即返回 jobId，实时输出走 WS 主题 compose-act-<id>-<file>，快照走 GET /:id/job?file=
		job, err := s.Compose.StartAction(idParam(c), req.File, req.Action)
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.start_action_failed", err)
			return
		}
		target := c.Param("id")
		if req.File != "" {
			target += " / " + req.File
		}
		s.audit(c, "compose.action", target+"→"+req.Action)
		c.JSON(http.StatusOK, gin.H{"ok": true, "jobId": job.ID, "status": "running"})
	})
	// 操作任务快照：返回自全局行号 since 起的输出行（WS 断连补齐 / 页面刷新恢复实时视图）
	// 手动终止当前任务（进程被终止，任务以 error 收尾；用于长时间无进度或误触发）
	g.POST("/:id/stop", func(c *gin.Context) {
		var req struct{ File string }
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := s.Compose.StopAction(idParam(c), req.File); err != nil {
			failErr(c, http.StatusBadRequest, "compose.stop_action_failed", err)
			return
		}
		s.audit(c, "compose.stop", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.GET("/:id/job", func(c *gin.Context) {
		job := s.Compose.LatestJob(idParam(c), c.Query("file"))
		if job == nil {
			c.JSON(http.StatusOK, gin.H{"found": false})
			return
		}
		c.JSON(http.StatusOK, gin.H{"found": true, "job": job.View(intParam(c.DefaultQuery("since", "0")))})
	})
	g.POST("/:id/refresh", func(c *gin.Context) {
		msg, err := s.Compose.Refresh(idParam(c))
		resp := gin.H{"ok": err == nil, "message": msg}
		if err != nil {
			resp["error"] = i18n.LocalizeDetail(localeOf(c), i18n.Wrap(err, "compose.refresh_failed", nil))
		}
		c.JSON(http.StatusOK, resp)
	})
	// zjpanel.json：查看声明文件原文
	g.GET("/:id/decl", func(c *gin.Context) {
		content, err := s.Compose.DeclJSON(idParam(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.decl_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"content": content})
	})
	// 按声明同步站点（导入/迁移恢复；返回孤儿站点提示）
	g.POST("/:id/sync-decl", func(c *gin.Context) {
		created, updated, orphans, err := s.Compose.SyncDecl(idParam(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "compose.sync_decl_failed", err)
			return
		}
		s.audit(c, "compose.sync-decl", i18n.L("audit.compose_sync", map[string]any{
			"created": created, "updated": updated,
		}))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "created": created, "updated": updated, "orphans": orphans,
			"message": i18n.T(localeOf(c), "compose.sync_decl_done", map[string]any{
				"created": created, "updated": updated,
			}),
		})
	})
	// 立即写出声明文件
	g.POST("/:id/write-decl", func(c *gin.Context) {
		if err := s.Compose.WriteDecl(idParam(c)); err != nil {
			failErr(c, http.StatusBadRequest, "compose.write_decl_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 已从面板删除的项目（恢复入口）
	g.GET("/hidden", func(c *gin.Context) {
		list, err := s.Compose.HiddenProjects()
		if err != nil {
			failErr(c, http.StatusInternalServerError, "compose.list_hidden_failed", err)
			return
		}
		c.JSON(http.StatusOK, list)
	})
	// 恢复已删除的项目（仅回到列表，不重建站点）
	g.POST("/:id/restore", func(c *gin.Context) {
		if err := s.Compose.Restore(idParam(c)); err != nil {
			failErr(c, http.StatusBadRequest, "compose.restore_failed", err)
			return
		}
		s.audit(c, "compose.restore", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 删除项目：删关联网站 + zjpanel.json，并从面板列表移除（目录与容器不动，可恢复/重新导入）
	g.DELETE("/:id", func(c *gin.Context) {
		removed, err := s.Compose.Remove(idParam(c))
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "compose.remove_failed", nil, gin.H{"removed": removed}, err)
			return
		}
		s.audit(c, "compose.remove", i18n.L("audit.compose_remove", map[string]any{"n": len(removed)}))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "removed": removed,
			"message": i18n.T(localeOf(c), "compose.remove_done", map[string]any{"n": len(removed)}),
		})
	})
}

// ===================== SSH 主机管理（终端用） =====================

func (s *Server) registerSshRoutes() {
	g := s.r.Group("/api/ssh", s.auth.Require())
	g.GET("/hosts", func(c *gin.Context) {
		var list []model.SshHost
		// 终端页列出所有非本机主机：有 SSH 凭据的主机以及已安装 Agent 的主机（纯 Agent 主机
		// authType=none 也能在 Agent 在线时直接开终端与文件管理，不再隐藏）。
		s.db.Where("(local = ? OR local IS NULL)", false).Order("id").Find(&list)
		items := []map[string]any{}
		for _, h := range list {
			online := s.Agent != nil && s.Agent.Online(h.ID)
			// 既没有 SSH 地址、Agent 又未上线的引导占位主机不在终端页展示（点开会失败）；
			// 在线的纯 Agent 主机（命令安装时 host 可能为空）正常展示并可直接开 Agent 终端。
			if strings.TrimSpace(h.Host) == "" && !online {
				continue
			}
			items = append(items, map[string]any{
				"id": h.ID, "name": h.Name, "host": h.Host, "port": h.Port,
				"username": h.Username, "authType": h.AuthType, "createdAt": h.CreatedAt,
				"online": online, "agentStatus": h.AgentStatus, "os": h.OS,
			})
		}
		c.JSON(http.StatusOK, items)
	})
	g.POST("/hosts", func(c *gin.Context) {
		var req struct {
			ID         uint   `json:"id"`
			Name       string `json:"name"`
			Host       string `json:"host"`
			Port       int    `json:"port"`
			Username   string `json:"username"`
			AuthType   string `json:"authType"`
			Password   string `json:"password"`
			PrivateKey string `json:"privateKey"`
			Passphrase string `json:"passphrase"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "ssh.host_required", nil)
			return
		}
		h := model.SshHost{}
		if req.ID > 0 {
			// 必须先查出已有记录再覆盖新字段：先构造 h 再 First(&h) 会把新 AuthType/名称/端口/用户名
			// 整行冲回旧库值（「切密钥保存后再编辑仍显示密码」的根因）。
			if err := s.db.First(&h, req.ID).Error; err != nil {
				fail(c, http.StatusBadRequest, "ssh.host_not_found", nil)
				return
			}
		}
		// 纯 Agent（none）主机可能没有 SSH 地址（一键命令安装），其余认证方式必须填主机地址与用户名。
		if (req.AuthType != "none" && strings.TrimSpace(req.Host) == "") ||
			(req.AuthType != "none" && strings.TrimSpace(req.Username) == "") {
			fail(c, http.StatusBadRequest, "ssh.host_required", nil)
			return
		}
		if req.Port <= 0 {
			req.Port = 22
		}
		if req.AuthType != "password" && req.AuthType != "key" && req.AuthType != "none" {
			if req.ID == 0 || h.AuthType == "none" {
				req.AuthType = "password"
			} else {
				req.AuthType = h.AuthType
			}
		}
		h.Name, h.Host, h.Port, h.Username, h.AuthType = req.Name, req.Host, req.Port, req.Username, req.AuthType
		if h.Name == "" {
			h.Name = req.Host
		}
		if h.Port == 0 {
			h.Port = 22
		}
		if h.Username == "" {
			h.Username = "root"
		}
		// 切换认证方式后库里必须存有对应凭据（新建或从 none/key 切到 password 等场景）
		if req.AuthType == "password" && req.Password == "" && h.PasswordEnc == "" {
			fail(c, http.StatusBadRequest, "ssh.password_required", nil)
			return
		}
		if req.AuthType == "key" && req.PrivateKey == "" && h.PrivateKeyEnc == "" {
			fail(c, http.StatusBadRequest, "ssh.private_key_required", nil)
			return
		}
		applyHostSecretFields(s.box, &h, req.Password, req.PrivateKey, req.Passphrase)
		if h.AgentStatus == "" {
			h.AgentStatus = "none"
		}
		if err := s.db.Save(&h).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "ssh.save_failed", err)
			return
		}
		s.audit(c, "ssh.host.save", h.Host)
		c.JSON(http.StatusOK, gin.H{"ok": true, "id": h.ID})
	})
	g.DELETE("/hosts/:id", func(c *gin.Context) {
		var h model.SshHost
		if err := s.db.First(&h, idParam(c)).Error; err == nil && h.Local {
			fail(c, http.StatusBadRequest, "ssh.builtin_undeletable", nil)
			return
		}
		s.db.Delete(&model.SshHost{}, idParam(c))
		s.audit(c, "ssh.host.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 测试连接
	g.POST("/hosts/:id/test", func(c *gin.Context) {
		client, err := terminal.DialHostByID(s.db, s.box, idParam(c))
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "ssh.test_failed", nil, gin.H{"ok": false}, err)
			return
		}
		_ = client.Close()
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

// applyHostSecretFields 把非空的密码/私钥/口令加密写入主机；传入新私钥但未填口令时清空旧口令，
// 防止旧 passphrase 残留导致无密码的新私钥按旧口令解析失败。
func applyHostSecretFields(box *pkg.SecretBox, h *model.SshHost, password, privateKey, passphrase string) {
	if password != "" {
		h.PasswordEnc = box.SealCtx(pkg.CtxSSHPassword, password)
	}
	if privateKey != "" {
		h.PrivateKeyEnc = box.SealCtx(pkg.CtxSSHPrivateKey, privateKey)
		if passphrase == "" {
			h.PassphraseEnc = ""
		}
	}
	if passphrase != "" {
		h.PassphraseEnc = box.SealCtx(pkg.CtxSSHPassphrase, passphrase)
	}
}

// ===================== 终端会话管理（刷新恢复标签用） =====================

func (s *Server) registerTerminalRoutes() {
	g := s.r.Group("/api/terminal", s.auth.Require())
	g.GET("/sessions", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Term.List())
	})
	g.DELETE("/sessions/:id", func(c *gin.Context) {
		s.Term.CloseSession(c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

// ===================== 公共维护页渲染（nginx 反代至此，无需登录） =====================

func (s *Server) registerMaintenanceRoute() {
	s.r.GET("/_maintenance/:domain", func(c *gin.Context) {
		domain := c.Param("domain")
		override := ""
		var siteRec struct {
			MaintenanceHTML string
		}
		if err := s.db.Table("sites").Select("maintenance_html as maintenance_html").Where("domain = ?", domain).Scan(&siteRec).Error; err == nil {
			override = siteRec.MaintenanceHTML
		}
		html := site.RenderMaintenance(s.cfg, override, domain, c.Query("message"))
		c.Header("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:")
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusOK, html)
	})
}

// ===================== 设置 / 审计 =====================

// entryPathSettingKey 安全入口路径在 Setting 表中的键。
const entryPathSettingKey = "security.entry_path"

// EntryPath 读取当前安全入口（规范化为带前导 /、无尾斜杠；未配置返回空串）。
// 应急开关 ZJPANEL_ENTRY_OFF=1 时强制关闭（忘记入口、无法登录时可在部署环境设置后重启）。
func (s *Server) EntryPath() string {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("ZJPANEL_ENTRY_OFF"))); v == "1" || v == "true" || v == "yes" {
		return ""
	}
	var rec model.Setting
	if err := s.db.Where("key = ?", entryPathSettingKey).First(&rec).Error; err != nil {
		return ""
	}
	p, err := NormalizeEntryPath(rec.Value)
	if err != nil {
		return ""
	}
	return p
}

// NormalizeEntryPath 校验并规范化安全入口：空=关闭；必须 / 开头、3-64 位字母数字_-，
// 且不能与后端/静态保留前缀冲突。
func NormalizeEntryPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	if p == "" || p == "/" {
		return "", nil
	}
	if len(p) < 3 || len(p) > 64 {
		return "", fmt.Errorf("入口路径长度需在 3-64 个字符之间")
	}
	for _, r := range p[1:] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return "", fmt.Errorf("入口路径仅支持字母、数字、下划线与连字符")
		}
	}
	reserved := []string{
		"/api", "/mcp", "/assets", "/map", "/plugin-assets", "/_maintenance",
		"/favicon", "/site.webmanifest", "/login", "/plugin",
	}
	for _, r := range reserved {
		if p == r || strings.HasPrefix(p, r+"/") {
			return "", fmt.Errorf("入口路径不能使用保留前缀 %s", r)
		}
	}
	return p, nil
}

func (s *Server) registerSettingsRoutes() {
	g := s.r.Group("/api/settings", s.auth.Require())
	g.GET("", func(c *gin.Context) {
		c.JSON(http.StatusOK, map[string]any{
			"dataDir": s.cfg.DataDir, "nginxPrefix": s.cfg.NginxPrefix,
			"nginxLogsDir": s.cfg.NginxLogsDir, "nginxHtmlDir": s.cfg.NginxHTMLDir,
			"composeRoot": s.cfg.ComposeRoot, "challengePort": s.cfg.ChallengePort,
			"updateUrl": s.cfg.UpdateURL, "port": s.cfg.Port,
		})
	})
	g.GET("/audit", func(c *gin.Context) {
		var logs []model.AuditLog
		if err := s.db.Limit(200).Order("id DESC").Find(&logs).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "settings.audit_failed", err)
			return
		}
		// action 是语言中立的机器 token；展示标签按当前语言在读取时填充。
		loc := localeOf(c)
		for i := range logs {
			logs[i].ActionLabel = auditActionLabel(loc, logs[i].Action)
		}
		c.JSON(http.StatusOK, logs)
	})

	// 语言偏好：mode=manual（默认，固定语言）| auto（跟随浏览器）。
	// GET 供设置页/前端启动同步；PUT 保存并即时热应用（后台通知语言随之切换）。
	g.GET("/locale", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.LocalePreference())
	})
	g.PUT("/locale", func(c *gin.Context) {
		var req struct {
			Mode   string `json:"mode"`
			Locale string `json:"locale"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		loc := i18n.Normalize(req.Locale)
		if loc == "" {
			fail(c, http.StatusBadRequest, "settings.locale_invalid", nil)
			return
		}
		if err := s.saveLocalePreference(req.Mode, loc); err != nil {
			failErr(c, http.StatusInternalServerError, "settings.save_failed", err)
			return
		}
		mode := i18n.NormalizeMode(req.Mode)
		c.JSON(http.StatusOK, gin.H{"ok": true, "mode": mode, "locale": loc, "initialized": true})
	})

	// 面板时区：首次登录由前端按浏览器时区落种子（initialized=false），之后保持不变；
	// 定时巡检/备份/证书/更新检查/清理/定时任务插件与页面时间显示均按此时区。
	g.GET("/timezone", func(c *gin.Context) {
		tz, initialized := s.TimezonePreference()
		c.JSON(http.StatusOK, gin.H{"timezone": tz, "initialized": initialized})
	})
	g.PUT("/timezone", func(c *gin.Context) {
		var req struct {
			Timezone string `json:"timezone"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		tz := strings.TrimSpace(req.Timezone)
		if !paneltz.IsKnown(tz) {
			fail(c, http.StatusBadRequest, "settings.timezone_invalid", nil)
			return
		}
		if err := s.saveTimezonePreference(tz); err != nil {
			failErr(c, http.StatusInternalServerError, "settings.save_failed", err)
			return
		}
		s.audit(c, "settings.timezone", tz)
		c.JSON(http.StatusOK, gin.H{"ok": true, "timezone": tz, "initialized": true})
	})

	// 日志保存：统一 WAF 全部日志（实时防护事件 + 访问日志命中）的保留天数，默认 7 天。
	g.GET("/logs", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"days": logretention.Days(s.db)})
	})
	g.PUT("/logs", func(c *gin.Context) {
		var req struct {
			Days int `json:"days"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || !logretention.Valid(req.Days) {
			fail(c, http.StatusBadRequest, "settings.logs_invalid", nil)
			return
		}
		rec := model.Setting{Key: logretention.SettingKey, Value: strconv.Itoa(req.Days)}
		if err := s.db.Save(&rec).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "settings.save_failed", err)
			return
		}
		// 缩短保留期时立即清理，不等下一次定时任务。
		now := time.Now()
		if s.WAF != nil {
			if _, err := s.WAF.PurgeLogs(req.Days, now); err != nil {
				slog.Warn("清理 WAF 访问日志命中失败", "err", err)
			}
		}
		if s.EdgeWAF != nil {
			if _, err := s.EdgeWAF.PurgeLogs(req.Days, now); err != nil {
				slog.Warn("清理 WAF 实时防护日志失败", "err", err)
			}
		}
		s.audit(c, "settings.logs", strconv.Itoa(req.Days)+"d")
		c.JSON(http.StatusOK, gin.H{"ok": true, "days": req.Days})
	})

	// 安全入口：读取当前入口路径（未配置为空串，表示不启用）
	g.GET("/entry", func(c *gin.Context) {
		entry := s.EntryPath()
		c.JSON(http.StatusOK, gin.H{"entryPath": entry, "enabled": entry != ""})
	})

	// 安全入口：保存（空串=关闭，恢复根路径可直接访问）
	g.PUT("/entry", func(c *gin.Context) {
		var req struct {
			EntryPath string `json:"entryPath"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		entry, err := NormalizeEntryPath(req.EntryPath)
		if err != nil {
			failErr(c, http.StatusBadRequest, "settings.entry_path_invalid", err)
			return
		}
		rec := model.Setting{Key: entryPathSettingKey, Value: entry}
		if err := s.db.Save(&rec).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "settings.save_failed", err)
			return
		}
		s.audit(c, "settings.entry", entry)
		c.JSON(http.StatusOK, gin.H{"ok": true, "entryPath": entry, "enabled": entry != ""})
	})
}

func idParam(c *gin.Context) uint {
	var id uint
	for _, ch := range c.Param("id") {
		if ch < '0' || ch > '9' {
			return 0
		}
		id = id*10 + uint(ch-'0')
	}
	return id
}
