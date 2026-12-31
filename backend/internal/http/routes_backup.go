package httpapi

import (
	"fmt"
	"html"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/backup"
	"zjpanel/backend/internal/i18n"
)

// registerBackupRoutes 备份与恢复：清单、生成、下载、删除、远程配置与上传/下载远程。
func (s *Server) registerBackupRoutes() {
	g := s.r.Group("/api/backup", s.auth.Require())

	// 可备份项清单（前端勾选渲染）
	g.GET("/items", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"items": backup.ItemMetas(localeOf(c))})
	})

	// 手动备份勾选范围（持久化，页面刷新后保留上次勾选）
	g.GET("/scope", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Backup.ScopeView())
	})

	g.PUT("/scope", func(c *gin.Context) {
		var req backup.ScopeConfig
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		v, err := s.Backup.SaveScope(req)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "backup.save_scope_failed", err)
			return
		}
		s.audit(c, "backup.scope", strings.Join(v.Items, ","))
		c.JSON(http.StatusOK, gin.H{"ok": true, "items": v.Items})
	})

	// 本地备份列表
	g.GET("/list", func(c *gin.Context) {
		list, err := s.Backup.List()
		if err != nil {
			failErr(c, http.StatusInternalServerError, "backup.list_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"list": list})
	})

	// 生成备份包（异步任务）：{items:[...]}，空/全选即完整配置迁移。立即返回 jobId，
	// 进度经 WS 主题 backup-job / GET /api/backup/job 展示。
	g.POST("/create", func(c *gin.Context) {
		var req struct {
			Items []string `json:"items"`
		}
		_ = c.ShouldBindJSON(&req)
		job, err := s.Backup.StartBuild(req.Items, backup.TriggerManual)
		if err != nil {
			failErr(c, http.StatusBadRequest, "backup.create_failed", err)
			return
		}
		s.audit(c, "backup.create", job.Target)
		c.JSON(http.StatusOK, gin.H{"ok": true, "jobId": job.ID})
	})

	// 任务进度快照：最新任务 + 自全局行号 since 起的日志（WS 断线/页面刷新补帧用）
	g.GET("/job", func(c *gin.Context) {
		since := 0
		if n, err := strconv.Atoi(c.Query("since")); err == nil {
			since = n
		}
		j := s.Backup.LatestJob()
		if j == nil {
			c.JSON(http.StatusOK, gin.H{"ok": true, "job": nil})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "job": j.View(since)})
	})

	// 历史任务列表（新→旧，不含日志行）
	g.GET("/jobs", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "jobs": s.Backup.JobSummaries()})
	})

	// 定时备份配置
	g.GET("/schedule", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Backup.ScheduleView())
	})

	g.PUT("/schedule", func(c *gin.Context) {
		var req backup.ScheduleConfig
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		v, err := s.Backup.SaveSchedule(req)
		if err != nil {
			failErr(c, http.StatusBadRequest, "backup.save_schedule_failed", err)
			return
		}
		s.audit(c, "backup.schedule", fmt.Sprintf("enabled=%v cron=%s", v.Enabled, v.Cron))
		c.JSON(http.StatusOK, gin.H{"ok": true, "schedule": v})
	})

	// 下载本地备份包
	g.GET("/download", func(c *gin.Context) {
		name := c.Query("name")
		p, err := s.Backup.OpenPath(name)
		if err != nil {
			fail(c, http.StatusBadRequest, "backup.not_found", nil)
			return
		}
		c.FileAttachment(p, filepath.Base(p))
	})

	// 删除本地备份包
	g.DELETE("/:name", func(c *gin.Context) {
		name := c.Param("name")
		if err := s.Backup.Delete(name); err != nil {
			failErr(c, http.StatusBadRequest, "backup.delete_failed", err)
			return
		}
		s.audit(c, "backup.delete", name)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 恢复：接收 multipart 备份包落临时文件后转异步任务（恢复耗时且需提醒重启，
	// 结果与错误在任务日志中展示；临时包由任务结束删除）
	g.POST("/restore", func(c *gin.Context) {
		file, err := c.FormFile("file")
		if err != nil {
			fail(c, http.StatusBadRequest, "backup.upload_required", nil)
			return
		}
		items := strings.Split(c.PostForm("items"), ",")
		// 先落到临时文件再恢复，避免直接从 multipart 流写回系统目录。
		tmp, err := s.Backup.RestoreUpload(file)
		if err != nil {
			failErr(c, http.StatusBadRequest, "backup.restore_upload_failed", err)
			return
		}
		job, err := s.Backup.StartRestore(tmp, items)
		if err != nil {
			s.Backup.RemoveTemp(tmp)
			failErr(c, http.StatusBadRequest, "backup.restore_failed", err)
			return
		}
		s.audit(c, "backup.restore", file.Filename)
		c.JSON(http.StatusOK, gin.H{"ok": true, "jobId": job.ID})
	})

	// 远程存储配置
	g.GET("/remote", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Backup.RemoteConfigView())
	})

	g.PUT("/remote", func(c *gin.Context) {
		var req backup.RemoteConfig
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if req.RemoteKeep != nil && *req.RemoteKeep < 1 {
			fail(c, http.StatusBadRequest, "backup.remote_keep_invalid", nil)
			return
		}
		if err := s.Backup.SaveRemote(req); err != nil {
			failErr(c, http.StatusInternalServerError, "backup.save_remote_failed", err)
			return
		}
		s.audit(c, "backup.remote", req.Kind)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 测试远程连通性（不保存）
	g.POST("/remote/test", func(c *gin.Context) {
		var req backup.RemoteConfig
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if err := s.Backup.TestRemote(req); err != nil {
			failErrWith(c, http.StatusOK, "backup.test_remote_failed", nil, gin.H{"ok": false}, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 备份包加密配置（age；密码 SecretBox 加密落库，回显仅 passwordSet）
	g.GET("/crypt", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		view, err := s.Backup.CryptView()
		if err != nil {
			if e, ok := i18n.Coded(err); ok && e.Code == "backup.crypt_unavailable" {
				fail(c, http.StatusServiceUnavailable, e.Code, nil)
			} else {
				fail(c, http.StatusInternalServerError, "backup.crypt_invalid", nil)
			}
			return
		}
		c.JSON(http.StatusOK, view)
	})

	g.PUT("/crypt", func(c *gin.Context) {
		var req backup.CryptConfig
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if err := s.Backup.SaveCrypt(req); err != nil {
			if e, ok := i18n.Coded(err); ok {
				status := http.StatusInternalServerError
				switch e.Code {
				case "backup.encryption_password_required":
					status = http.StatusBadRequest
				case "backup.crypt_unavailable":
					status = http.StatusServiceUnavailable
				}
				fail(c, status, e.Code, nil)
				return
			}
			fail(c, http.StatusInternalServerError, "backup.save_crypt_failed", nil)
			return
		}
		s.audit(c, "backup.crypt", fmt.Sprintf("enabled=%v", req.Enabled))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 上传本地备份到远程（异步任务）
	g.POST("/:name/upload-remote", func(c *gin.Context) {
		name := c.Param("name")
		job, err := s.Backup.StartUpload(name, backup.TriggerManual)
		if err != nil {
			failErr(c, http.StatusBadRequest, "backup.upload_remote_failed", err)
			return
		}
		s.audit(c, "backup.upload-remote", name)
		c.JSON(http.StatusOK, gin.H{"ok": true, "jobId": job.ID})
	})

	// 从远程拉取到本地（异步任务）
	g.POST("/:name/download-remote", func(c *gin.Context) {
		name := c.Param("name")
		job, err := s.Backup.StartDownload(name)
		if err != nil {
			failErr(c, http.StatusBadRequest, "backup.download_remote_failed", err)
			return
		}
		s.audit(c, "backup.download-remote", name)
		c.JSON(http.StatusOK, gin.H{"ok": true, "jobId": job.ID})
	})

	// ---- 云盘 OAuth（Google Drive / OneDrive）----

	// 回调地址：必须原样配置到 Google / Azure 的 OAuth 应用里。
	g.GET("/remote/redirect-uri", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"redirectUri": oauthRedirectURI(c)})
	})

	// 发起授权：返回授权页地址，由前端打开新窗口。
	g.POST("/oauth/start", func(c *gin.Context) {
		var req struct {
			Kind        string `json:"kind"`
			Return      string `json:"return"`
			RedirectURI string `json:"redirectUri"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Kind == "" {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		redirect := req.RedirectURI
		if redirect == "" {
			redirect = oauthRedirectURI(c)
		}
		authURL, err := s.Backup.OAuthAuthorizeURL(req.Kind, redirect, req.Return)
		if err != nil {
			failErr(c, http.StatusBadRequest, "backup.oauth_start_failed", err)
			return
		}
		s.audit(c, "backup.oauth.start", req.Kind)
		// ok 字段保持回传：老前端按 r.ok && r.url 判断，缺 ok 会被当成发起失败。
		c.JSON(http.StatusOK, gin.H{"ok": true, "url": authURL, "redirectUri": redirect})
	})

	// 授权回调：Google / Microsoft 会把浏览器重定向到这里（顶层导航带 Cookie，登录态可用）。
	// 校验一次性 state 后换取令牌，成功落库刷新令牌与账号。
	g.GET("/oauth/callback", func(c *gin.Context) {
		if e := c.Query("error"); e != "" {
			desc := c.Query("error_description")
			if desc == "" {
				desc = e
			}
			renderOAuthResult(c, false, i18n.T(localeOf(c), "backup.oauth.not_completed", nil), desc, "/")
			return
		}
		st, ok := backup.TakeOAuthState(c.Query("state"))
		if !ok {
			renderOAuthResult(c, false, i18n.T(localeOf(c), "backup.oauth.verification_failed", nil),
				i18n.T(localeOf(c), "backup.oauth.state_mismatch", nil), "/")
			return
		}
		redirect := st.RedirectURI
		if redirect == "" {
			redirect = oauthRedirectURI(c)
		}
		account, err := s.Backup.CompleteOAuth(st.Kind, c.Query("code"), redirect)
		if err != nil {
			loc := localeOf(c)
			detail := err.Error()
			if loc != i18n.ZH && i18n.HasCJK(detail) {
				detail = i18n.T(loc, "backup.oauth.failed_hint", nil)
			}
			renderOAuthResult(c, false, i18n.T(loc, "backup.oauth.failed", nil), detail, st.ReturnPath)
			return
		}
		s.audit(c, "backup.oauth.callback", st.Kind)
		loc := localeOf(c)
		detail := i18n.T(loc, "backup.oauth.cloud_connected", nil)
		if account != "" {
			detail = i18n.T(loc, "backup.oauth.authorized_account", nil) + " " + account
		}
		renderOAuthResult(c, true, i18n.T(loc, "backup.oauth.success", nil), detail, st.ReturnPath)
	})

	// 撤销授权：清除刷新令牌，保留客户端凭据便于重新授权。
	g.POST("/oauth/clear", func(c *gin.Context) {
		if err := s.Backup.ClearOAuth(); err != nil {
			failErr(c, http.StatusInternalServerError, "backup.oauth_clear_failed", err)
			return
		}
		s.audit(c, "backup.oauth.clear", "")
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

// oauthRedirectURI 计算对外回调地址：优先代理透传的协议与主机，保证与用户浏览器地址一致。
func oauthRedirectURI(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := c.Request.Host
	if h := c.GetHeader("X-Forwarded-Host"); h != "" {
		host = h
	}
	return scheme + "://" + host + "/api/backup/oauth/callback"
}

// renderOAuthResult 授权结果页：尝试自动关闭标签页，否则给出返回面板的链接。
func renderOAuthResult(c *gin.Context, ok bool, title, detail, returnPath string) {
	if returnPath == "" || !strings.HasPrefix(returnPath, "/") {
		returnPath = "/"
	}
	color := "#10b981"
	if !ok {
		color = "#ef4444"
	}
	loc := localeOf(c)
	lang := "en"
	if loc == i18n.ZH {
		lang = "zh-CN"
	}
	returnText := i18n.T(loc, "backup.oauth.return_panel", nil)
	page := fmt.Sprintf(`<!doctype html>
<html lang="%s"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#0b1220;
font-family:system-ui,-apple-system,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;color:#e2e8f0}
.card{width:min(420px,calc(100%% - 32px));padding:32px 28px;border-radius:14px;background:#151c2c;border:1px solid rgba(148,163,184,.18);
box-shadow:0 20px 50px rgba(2,6,23,.5);text-align:center}
.dot{width:44px;height:44px;margin:0 auto 16px;border-radius:50%%;display:grid;place-items:center;font-size:22px;color:#fff;background:%s}
h1{margin:0 0 8px;font-size:19px;font-weight:600}
p{margin:0;font-size:13px;line-height:1.7;color:#94a3b8;word-break:break-all}
a{display:inline-block;margin-top:18px;font-size:13px;color:#93c5fd;text-decoration:none}
</style></head><body><div class="card">
<div class="dot">%s</div><h1>%s</h1><p>%s</p>
<a href="%s">%s</a>
</div><script>setTimeout(function(){try{window.close()}catch(e){}},900)</script></body></html>`,
		lang, html.EscapeString(title), color, map[bool]string{true: "✓", false: "!"}[ok],
		html.EscapeString(title), html.EscapeString(detail), html.EscapeString(returnPath), html.EscapeString(returnText))
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}
