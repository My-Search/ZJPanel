package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/opsagent"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin"
	"zjpanel/backend/internal/update"
	sdk "zjpanel/backend/sdk/plugin"
)

// ===================== MCP（聚合端点 + API Key 管理） =====================

func (s *Server) registerMCPRoutes() {
	// /mcp：唯一对外 MCP 端点（API Key 鉴权；核心工具 + 插件工具聚合）
	// API Key 校验缓存：agent 客户端高频轮询时避免每请求全表扫；
	// last_used_at 至多每分钟同步一次。TTL 60 秒，删除 Key 时主动清空缓存保证即时吊销。
	type keyEntry struct {
		validUntil, lastSync time.Time
		id                   uint
		name, scope          string
	}
	var keyMu sync.Mutex
	keyCache := map[string]*keyEntry{}
	keyCacheCheck := func(hash string) (*keyEntry, bool, bool) {
		keyMu.Lock()
		defer keyMu.Unlock()
		now := pkg.Now()
		e, ok := keyCache[hash]
		if !ok || now.After(e.validUntil) {
			delete(keyCache, hash)
			return nil, false, false
		}
		if now.Sub(e.lastSync) >= time.Minute {
			e.lastSync = now
			return e, true, true
		}
		return e, true, false
	}
	keyCachePut := func(hash string, rec *model.ApiKey) {
		keyMu.Lock()
		defer keyMu.Unlock()
		keyCache[hash] = &keyEntry{
			validUntil: pkg.Now().Add(time.Minute), lastSync: pkg.Now(),
			id: rec.ID, name: rec.Name, scope: normalizeKeyScope(rec.Scope),
		}
	}
	keyCacheClear := func() {
		keyMu.Lock()
		defer keyMu.Unlock()
		keyCache = map[string]*keyEntry{}
	}
	mcpAuth := func(c *gin.Context) {
		rateKey := "mcp:" + c.ClientIP()
		if !loginAllow(rateKey) {
			fail(c, http.StatusTooManyRequests, "mcp.error.too_many_attempts", nil)
			c.Abort()
			return
		}
		key := mcp.ValidateKey(c.Request)
		if key == "" {
			fail(c, http.StatusUnauthorized, "mcp.error.api_key_required", nil)
			c.Abort()
			return
		}
		keyHash := pkg.SHA256Hex(key)
		var caller mcp.Caller
		needSync := false
		if entry, valid, sync := keyCacheCheck(keyHash); valid {
			caller = mcp.Caller{KeyID: entry.id, KeyName: entry.name, Scope: entry.scope}
			needSync = sync
		} else {
			var keys []model.ApiKey
			s.db.Find(&keys)
			hit := false
			for i := range keys {
				if subtle.ConstantTimeCompare([]byte(keyHash), []byte(keys[i].Hash)) == 1 {
					hit = true
					caller = mcp.Caller{KeyID: keys[i].ID, KeyName: keys[i].Name, Scope: normalizeKeyScope(keys[i].Scope)}
					keyCachePut(keyHash, &keys[i])
					break
				}
			}
			if !hit {
				loginRecordFail(rateKey)
				fail(c, http.StatusUnauthorized, "mcp.error.api_key_invalid", nil)
				c.Abort()
				return
			}
			needSync = true
		}
		if needSync {
			now := pkg.Now()
			s.db.Model(&model.ApiKey{}).Where("hash = ?", keyHash).Update("last_used_at", &now)
		}
		c.Request = c.Request.WithContext(mcp.WithCaller(c.Request.Context(), caller))
		c.Next()
	}
	// 所有 /mcp tools/call 统一审计（含拒绝），参数脱敏后落库。
	s.MCPSrv.SetAudit(func(ev mcp.AuditEvent) {
		action := "mcp.tool.call"
		if ev.Denied {
			action = "mcp.tool.denied"
		}
		via := ""
		if ev.Via != "" {
			via = " via=" + ev.Via
		}
		detail := fmt.Sprintf("key=%d/%s scope=%s tool=%s action=%s%s ms=%d isError=%t denied=%t reason=%s args=%s",
			ev.Caller.KeyID, ev.Caller.KeyName, ev.Caller.Scope, ev.Tool, ev.Action, via,
			ev.Duration.Milliseconds(), ev.IsError, ev.Denied, ev.Reason, redactMCPArgs(ev.Args))
		if len(detail) > 4000 {
			detail = detail[:4000] + "…"
		}
		s.db.Create(&model.AuditLog{Time: timeNow(), Action: action, Detail: detail, IP: "mcp"})
	})
	// 危险动作放行开关与内置运维 Agent「自动处置」模式共用同一项设置：
	// AI 设置里的「允许自动执行危险动作」（默认关闭）。
	s.MCPSrv.SetAllowDestructive(func() bool {
		return s.OpsAgent != nil && s.OpsAgent.AgentConfig().AllowDestructive
	})
	s.r.POST("/mcp", mcpAuth, gin.WrapH(s.MCPSrv.Handler()))
	s.r.GET("/mcp", mcpAuth, func(c *gin.Context) {
		fail(c, http.StatusMethodNotAllowed, "mcp.error.post_only", nil)
	})

	g := s.r.Group("/api/mcp", s.auth.Require())
	g.GET("/keys", func(c *gin.Context) {
		var keys []model.ApiKey
		s.db.Order("id").Find(&keys)
		c.JSON(http.StatusOK, keys)
	})
	g.POST("/keys", func(c *gin.Context) {
		var req struct {
			Name  string `json:"name"`
			Scope string `json:"scope"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Name == "" {
			fail(c, http.StatusBadRequest, "mcp.error.name_required", nil)
			return
		}
		scope := strings.ToLower(strings.TrimSpace(req.Scope))
		if scope == "" {
			scope = "read"
		}
		if scope != "read" && scope != "write" && scope != "admin" {
			fail(c, http.StatusBadRequest, "mcp.error.scope_invalid", nil)
			return
		}
		plain := "zjp_" + pkg.RandomHex(24)
		rec := model.ApiKey{Name: req.Name, Prefix: plain[:10], Hash: pkg.SHA256Hex(plain), Scope: scope, CreatedAt: pkg.Now()}
		if err := s.db.Create(&rec).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "mcp.error.key_create_failed", err)
			return
		}
		s.audit(c, "mcp.key.create", fmt.Sprintf("%s scope=%s", req.Name, scope))
		c.JSON(http.StatusOK, gin.H{"id": rec.ID, "name": rec.Name, "scope": scope, "key": plain,
			"note": i18n.T(localeOf(c), "mcp.key.save_now_note", nil)})
	})
	g.DELETE("/keys/:id", func(c *gin.Context) {
		s.db.Delete(&model.ApiKey{}, idParam(c))
		keyCacheClear() // 吊销即时生效：清空校验缓存，后续请求全量回库比对
		s.audit(c, "mcp.key.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.GET("/tools", func(c *gin.Context) {
		tools := []map[string]any{}
		for _, t := range s.MCPReg.ListLocalized(localeOf(c)) {
			tools = append(tools, map[string]any{
				"name": t.Name, "description": t.Description, "owner": t.Owner,
				"category": t.Category,
				"mutating": t.Mutating, "readOnly": t.IsReadOnly(), "destructive": t.HasDestructive(),
				"actions": t.Actions,
				"group":   t.Group, "groupLabel": t.GroupLabel, "groupSummary": t.GroupSummary,
				"collapsed": t.Group != "",
			})
		}
		c.JSON(http.StatusOK, tools)
	})
}

// ===================== 更新 =====================

func (s *Server) registerUpdateRoutes() {
	// 公开只读状态：更新必然重启进程/重建容器，而会话是内存态重启必失效；
	// 若版本查询仍需登录，页面在重启后只能永远收到 401（"更新一直不完成"的根因）。
	// 仅回版本号与更新状态，不含清单正文/下载地址。
	s.r.GET("/api/update/status", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Updater.Status(s.auth.Current(c) != nil))
	})

	g := s.r.Group("/api/update", s.auth.Require())
	g.GET("/current", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"version": update.CurrentVersion()})
	})
	g.POST("/check", func(c *gin.Context) {
		res, err := s.Updater.CheckFast()
		if err != nil {
			failErr(c, http.StatusBadRequest, "update.check_failed", err)
			return
		}
		c.JSON(http.StatusOK, res)
	})
	// 逐版本日志独立拉取：检查先快速返回版本结论，日志晚到不阻塞「有无更新」。
	g.POST("/changelog", func(c *gin.Context) {
		entries, changelogErr, err := s.Updater.Changelog()
		if err != nil {
			failErr(c, http.StatusBadRequest, "update.changelog_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"changelog": entries, "changelogError": changelogErr})
	})
	g.POST("/apply", func(c *gin.Context) {
		msg, err := s.Updater.Apply()
		if err != nil {
			s.audit(c, "update.apply", msg)
			failErrWith(c, http.StatusOK, "update.apply_failed", nil, gin.H{"ok": false}, err)
			return
		}
		s.audit(c, "update.apply", msg)
		// 更新在后台推进（拉镜像/下载/替换/重建），进度与失败原因走 /api/update/status。
		c.JSON(http.StatusOK, gin.H{"ok": true, "started": true, "message": msg})
	})
	// 关闭已完成/失败的提示卡（不改动运行中的任务）。
	g.POST("/ack", func(c *gin.Context) {
		s.Updater.Ack()
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

// compactUpdateCheck 裁剪 update_check 的 MCP 输出：
// 更新日志只回最近 3 个版本、单篇 1200 字，避免长 Release 正文撑爆模型上下文。
func compactUpdateCheck(res map[string]any) map[string]any {
	entries, ok := res["changelog"].([]update.ChangelogEntry)
	if !ok {
		return res
	}
	if len(entries) > 3 {
		res["changelogTotal"] = len(entries)
		entries = entries[:3]
	}
	for i := range entries {
		if r := []rune(entries[i].Notes); len(r) > 1200 {
			entries[i].Notes = string(r[:1200]) + "…"
		}
	}
	res["changelog"] = entries
	return res
}

// ===================== 插件 =====================

func (s *Server) registerPluginRoutes() {
	g := s.r.Group("/api/plugins", s.auth.Require())
	s.registerPluginPlatform(g)
	g.GET("", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Plugins.ListLocalized(localeOf(c)))
	})
	g.POST("/install", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<20)
		fh, err := c.FormFile("file")
		if err != nil {
			fail(c, http.StatusBadRequest, "plugin.admin.error.install_zip_required", nil)
			return
		}
		f, err := fh.Open()
		if err != nil {
			failErr(c, http.StatusBadRequest, "plugin.admin.error.install_failed", err)
			return
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
		if err != nil || len(data) > 32<<20 {
			fail(c, http.StatusBadRequest, "plugin.admin.error.install_zip_read", nil)
			return
		}
		id, err := s.Plugins.InstallReviewed(data, "zip", c.Query("digest"))
		if err != nil {
			s.audit(c, "plugin.install", i18n.L("audit.plugin_install_failed", map[string]any{
				"file": fh.Filename, "error": i18n.Detail(i18n.LastSeen(), err.Error()),
			})) // 失败也留痕，记录来源文件名与原因
			failErrWith(c, http.StatusBadRequest, "plugin.admin.error.install_failed", nil, gin.H{"ok": false}, err)
			return
		}
		s.audit(c, "plugin.install", id)
		c.JSON(http.StatusOK, gin.H{"ok": true, "id": id})
	})
	// 从 GitHub 安装：仓库地址（owner/repo）、归档 zip 或 Release zip 直链。
	g.POST("/install-github", func(c *gin.Context) {
		var req struct {
			URL string `json:"url"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.URL) == "" {
			fail(c, http.StatusBadRequest, "plugin.admin.error.github_url_required", nil)
			return
		}
		// 失败同样留痕：detail 记来源 URL 与原因，便于排查仓库是否公开、地址是否有效。
		auditFailed := func(err error) string {
			return i18n.L("audit.github_install_failed", map[string]any{"url": req.URL, "error": err.Error()})
		}
		data, source, err := plugin.DownloadGitHubZip(req.URL)
		if err != nil {
			s.audit(c, "plugin.install.github", auditFailed(err))
			failErr(c, http.StatusBadRequest, "plugin.admin.error.install_failed", err)
			return
		}
		id, err := s.Plugins.InstallReviewed(data, "github", c.Query("digest"), req.URL)
		if err != nil {
			s.audit(c, "plugin.install.github", auditFailed(err))
			failErr(c, http.StatusBadRequest, "plugin.admin.error.install_failed", err)
			return
		}
		s.audit(c, "plugin.install.github", id)
		c.JSON(http.StatusOK, gin.H{"ok": true, "id": id, "source": source})
	})
	g.POST("/:id/enable", func(c *gin.Context) {
		if err := s.Plugins.Enable(c.Param("id")); err != nil {
			if e, ok := i18n.Coded(err); ok {
				fail(c, 400, e.Code, gin.H(e.Params))
				return
			}
			failErr(c, http.StatusBadRequest, "plugin.admin.error.enable_failed", err)
			return
		}
		s.audit(c, "plugin.enable", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/:id/disable", func(c *gin.Context) {
		if err := s.Plugins.Disable(c.Param("id")); err != nil {
			failErr(c, http.StatusBadRequest, "plugin.admin.error.disable_failed", err)
			return
		}
		s.audit(c, "plugin.disable", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.DELETE("/:id", func(c *gin.Context) {
		if err := s.Plugins.Uninstall(c.Param("id")); err != nil {
			failErr(c, http.StatusBadRequest, "plugin.admin.error.uninstall_failed", err)
			return
		}
		s.audit(c, "plugin.uninstall", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.GET("/menu", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Plugins.MenuItems(localeOf(c)))
	})
	g.GET("/:id/settings", func(c *gin.Context) {
		defs, values, err := s.pluginSettingsView(c.Param("id"), localeOf(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "plugin.admin.error.settings_read_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"settings": defs, "values": values})
	})
	savePluginSettings := func(c *gin.Context) {
		id := c.Param("id")
		var req map[string]string
		if err := c.ShouldBindJSON(&req); err != nil {
			failErr(c, http.StatusBadRequest, "plugin.admin.error.settings_save_failed", err)
			return
		}
		if err := s.savePluginSettingsValues(id, req); err != nil {
			if e, ok := i18n.Coded(err); ok {
				fail(c, 400, e.Code, gin.H(e.Params))
				return
			}
			failErr(c, http.StatusBadRequest, "plugin.admin.error.settings_save_failed", err)
			return
		}
		s.audit(c, "plugin.settings", id)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
	g.PUT("/:id/settings", savePluginSettings)
	g.POST("/:id/settings", savePluginSettings)

	// 插件继承 MCP：手动刷新某个 Server 的工具清单（如官方 MCP 工具集变化）。
	g.POST("/:id/inherited-mcp/:sid/sync", func(c *gin.Context) {
		st, err := s.Plugins.SyncInheritedMCP(c.Request.Context(), c.Param("id"), c.Param("sid"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "plugin.admin.error.inherited_mcp_sync_failed", err)
			return
		}
		s.audit(c, "plugin.inherited_mcp.sync", c.Param("id")+"/"+c.Param("sid"))
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
	})

	// 插件 API 动态派发
	s.r.Any("/api/plugin/:id/*path", s.auth.Require(), func(c *gin.Context) {
		s.Plugins.DispatchRoute(c.Writer, c.Request, c.Param("id"), c.Param("path"))
	})
	// 插件免鉴权公开路由（外部服务回调，如 CI webhook；签名/令牌由插件自行校验）
	s.r.Any("/api/pub/plugin/:id/*path", func(c *gin.Context) {
		limitBody(c, maxPubBody)
		s.Plugins.DispatchPublicRoute(c.Writer, c.Request, c.Param("id"), c.Param("path"))
	})
	// 插件前端资产（iframe 承载；同源 cookie 鉴权）
	s.r.GET("/plugin-assets/:id/*path", s.auth.Require(), func(c *gin.Context) {
		s.Plugins.ServeAsset(c.Writer, c.Request, c.Param("id"), c.Param("path"))
	})
	s.r.GET("/plugin-assets/:id", s.auth.Require(), func(c *gin.Context) {
		s.Plugins.ServeAsset(c.Writer, c.Request, c.Param("id"), "/index.html")
	})
	// 插件页共享 i18n 运行时：独立前缀，避免与 /plugin-assets/:id 的通配段冲突。
	s.r.GET("/plugin-shared/*path", s.auth.Require(), func(c *gin.Context) {
		rel := strings.TrimPrefix(c.Param("path"), "/")
		rel = filepath.Clean(rel)
		if rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			c.Status(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "no-cache")
		c.Header("Vary", "Accept-Language")
		c.File(filepath.Join(s.cfg.AppDir, "plugin-assets", "_shared", rel))
	})
}

// pluginSettingsView 读取插件设置定义与当前值（password 类型只返回掩码，不明文回显）。
// HTTP 设置页与 MCP 插件管理工具共用，保证两边行为一致。
func (s *Server) pluginSettingsView(id string, loc i18n.Locale) ([]sdk.SettingDef, map[string]string, error) {
	if !plugin.ValidID(id) {
		return nil, nil, fmt.Errorf("非法插件 ID")
	}
	defs := []sdk.SettingDef{}
	values := map[string]string{}
	found := false
	for _, p := range s.Plugins.ListLocalized(loc) {
		if p.ID != id {
			continue
		}
		found = true
		for _, sd := range p.Settings {
			defs = append(defs, sd)
			if value, err := s.Plugins.SettingView(id, sd); err == nil {
				values[sd.Key] = value
			} else if sd.Default != "" {
				values[sd.Key] = sd.Default
			}
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("插件不存在: %s", id)
	}
	return defs, values, nil
}

// savePluginSettingsValues 保存插件设置，仅对运行中的实例重载。
// password 字段收到掩码占位时保留既有密文；空字符串表示清空。
func (s *Server) savePluginSettingsValues(id string, req map[string]string) error {
	return s.Plugins.SaveSettings(id, req)
}

// registerMCPTools 注册核心 MCP 工具（与插件工具聚合在同一注册表，经唯一 /mcp 对外暴露）。
func (s *Server) registerMCPTools() {
	jstr := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	reg := func(name, desc string, schema map[string]any, h func(args map[string]any) (string, error)) {
		_ = s.MCPReg.Register(&mcp.Tool{Name: name, Description: desc, InputSchema: schema, Handler: h, Owner: "core"})
	}
	// 文件读写编辑：默认面板本机，hostId 指定远端主机（Agent 窗口读取 / SFTP）。read_file 同时支持
	// 文本窗口分页、tail、目录清单与图片（路径或 URL），返回紧凑 JSON。
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:        "read_file",
		Description: "读取文件（按需只读窗口，不整文件搬）：读源码片段用 offset+limit 一次取行区间（lineNumbers=true 每行带行号）；大文件用 offsetBytes/nextOffsetBytes 续读、tailLines 看日志末尾；path 传目录时返回条目清单（Windows/macOS 没有 ls，用它列目录）；图片按路径或 URL 读取并压缩；返回紧凑 JSON（fileBytes/startByte/endByte/truncated/nextOffsetBytes/content）",
		InputSchema: opsagent.ReadFileSchema(),
		RichHandler: s.OpsAgent.ToolReadFile,
		Owner:       "core",
	})
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:        "write_file",
		Description: "写入文件（默认覆盖，可 append）：自动创建父目录，mode 可指定权限；返回 {ok,path,bytes,lines,sha256,firstLine,lastLine,append} 可直接核对内容是否完整",
		InputSchema: opsagent.WriteFileSchema(),
		RichHandler: s.OpsAgent.ToolWriteFile,
		Owner:       "core",
		Mutating:    true,
	})
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:        "edit_file",
		Description: "精确编辑文本文件：old_string 唯一匹配后替换为 new_string；多处匹配需 replace_all=true；失配时报最接近片段/行号/首个差异；返回 {ok,path,replacements,bytes,lines,sha256,firstLine,lastLine}",
		InputSchema: opsagent.EditFileSchema(),
		RichHandler: s.OpsAgent.ToolEditFile,
		Owner:       "core",
		Mutating:    true,
	})
	reg("panel_notify", "发送一条面板统一通知（站内信必发；邮件等外发渠道按类型订阅设置发送）",
		map[string]any{"type": "object", "properties": map[string]any{
			"type":  map[string]any{"type": "string", "description": "消息类型，建议带前缀（如 ops.backup）"},
			"level": map[string]any{"type": "string", "enum": []string{"info", "warn", "error"}, "description": "级别，默认 info"},
			"title": map[string]any{"type": "string", "description": "标题"},
			"body":  map[string]any{"type": "string", "description": "正文"},
		}, "required": []string{"title"}},
		func(args map[string]any) (string, error) {
			title, _ := args["title"].(string)
			if s.Notify == nil || strings.TrimSpace(title) == "" {
				return "", fmt.Errorf("title 必填")
			}
			nType, _ := args["type"].(string)
			if nType == "" {
				nType = "mcp.manual"
			}
			level, _ := args["level"].(string)
			body, _ := args["body"].(string)
			s.Notify.Send("mcp", notify.Input{Type: nType, Level: level, Title: title, Body: body})
			return jstr(map[string]any{"ok": true}), nil
		})
	reg("panel_info", "获取面板概览（版本/站点数/容器数/证书临期/安全态势/最近备份任务）。排查问题的首查工具",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			var siteCnt int64
			s.db.Model(&model.Site{}).Count(&siteCnt)
			containers, _ := s.Docker.ContainersList()
			out := map[string]any{
				"version":    update.CurrentVersion(),
				"sites":      siteCnt,
				"containers": len(containers),
			}
			// 证书临期：30 天内到期的任务数（与证书任务列表的 daysLeft 口径一致）
			var tasks []model.CertTask
			s.db.Find(&tasks)
			expiring := 0
			for _, t := range tasks {
				if info := s.Cert.LatestCert(t.ID); info != nil && time.Until(info.NotAfter).Hours() < 30*24 {
					expiring++
				}
			}
			out["certTasks"], out["certExpiringIn30d"] = len(tasks), expiring
			// 安全态势：健康级别与当前活跃的严重事件数（快照实时生成，无 DB 开销）
			snap := s.Security.Latest()
			out["securityLevel"], out["securityCriticalActive"] = snap.Level, snap.Active
			// 最近一次备份任务（可能为空 = 从未备份）
			if jb := s.Backup.LatestJob(); jb != nil {
				v := jb.View(0)
				out["lastBackup"] = map[string]any{"kind": v.Kind, "status": v.Status, "startedAt": v.StartedAt}
			}
			return jstr(out), nil
		})
	reg("get_metrics", "获取服务器实时指标",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			return jstr(s.Metrics.Snapshot()), nil
		})
	// ---- 版本更新（只读检查；apply 会中断面板与 MCP 会话，不暴露给 MCP） ----
	reg("update_check", "检查面板是否有新版本（只读；不执行更新）；有新版本时附当前到最新版本的部分更新日志",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			res, err := s.Updater.Check()
			if err != nil {
				return "", err
			}
			return jstr(compactUpdateCheck(res)), nil
		})

	// ---- 插件管理（通用）：列插件、读写配置 JSON、启停、安装/卸载 ----
	if s.Plugins != nil {
		_ = s.MCPReg.Register(&mcp.Tool{
			Name:        "plugin_manage",
			Description: "管理插件：action=list 列出插件（含设置定义与继承 MCP 同步状态）；get_config 读取插件配置 JSON；set_config 提交配置 JSON（password 留 ******** 表示不修改）；enable/disable 启停；install_github 从 GitHub 安装；uninstall 卸载外部插件",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"list", "get_config", "set_config", "enable", "disable", "install_github", "uninstall"},
						"description": "操作类型",
					},
					"id":     map[string]any{"type": "string", "description": "插件 ID（list 之外必填）"},
					"values": map[string]any{"type": "object", "description": "set_config 的配置键值 JSON（也可用 config 字段）"},
					"config": map[string]any{"type": "object", "description": "values 的别名"},
					"url":    map[string]any{"type": "string", "description": "install_github 的 GitHub 仓库地址/归档 zip 直链"},
				},
				"required": []string{"action"},
			},
			Owner: "core", Category: "plugin", Mutating: true,
			Actions: map[string]mcp.ActionSpec{
				"list":           {Desc: "列出全部插件、运行状态与继承 MCP 同步状态"},
				"get_config":     {Desc: "读取插件设置定义与当前值（password 掩码）"},
				"set_config":     {Mutating: true, Scope: "write", Desc: "保存插件配置，仅重载正在运行的插件"},
				"enable":         {Mutating: true, Scope: "write", Desc: "启用插件"},
				"disable":        {Mutating: true, Scope: "write", Desc: "停用插件"},
				"install_github": {Mutating: true, Destructive: true, LongRunning: true, Scope: "admin", Desc: "从 GitHub 安装插件（仅安装，需管理员授权后才能启用）"},
				"uninstall":      {Mutating: true, Destructive: true, Scope: "admin", Desc: "卸载外部插件（内置插件不可卸载）"},
			},
			Handler: func(args map[string]any) (string, error) {
				action, _ := args["action"].(string)
				action = strings.TrimSpace(action)
				id, _ := args["id"].(string)
				id = strings.TrimSpace(id)
				needID := func() error {
					if id == "" {
						return fmt.Errorf("action=%s 需要 id", action)
					}
					return nil
				}
				// install_github/uninstall 已声明为 Destructive 动作：风险门控统一由
				// 动作级门控（admin 作用域 + AI 设置「允许自动执行危险动作」）负责，不再另要 confirm 参数。
				switch action {
				case "list":
					return jstr(map[string]any{"plugins": s.Plugins.ListLocalized(i18n.LastSeen())}), nil
				case "get_config":
					if err := needID(); err != nil {
						return "", err
					}
					defs, values, err := s.pluginSettingsView(id, i18n.LastSeen())
					if err != nil {
						return "", err
					}
					return jstr(map[string]any{"id": id, "settings": defs, "values": values}), nil
				case "set_config":
					if err := needID(); err != nil {
						return "", err
					}
					raw, _ := args["values"].(map[string]any)
					if raw == nil {
						raw, _ = args["config"].(map[string]any)
					}
					if raw == nil {
						return "", fmt.Errorf("set_config 需要 values/config 对象")
					}
					values := make(map[string]string, len(raw))
					for k, v := range raw {
						switch x := v.(type) {
						case nil:
							values[k] = ""
						case string:
							values[k] = x
						case float64:
							values[k] = strconv.FormatFloat(x, 'f', -1, 64)
						case bool:
							values[k] = strconv.FormatBool(x)
						default:
							values[k] = fmt.Sprint(x)
						}
					}
					if err := s.savePluginSettingsValues(id, values); err != nil {
						return "", err
					}
					s.auditMCP("plugin.settings", id+" (via MCP)")
					defs, current, err := s.pluginSettingsView(id, i18n.LastSeen())
					if err != nil {
						return "", err
					}
					return jstr(map[string]any{"ok": true, "id": id, "settings": defs, "values": current}), nil
				case "enable":
					if err := needID(); err != nil {
						return "", err
					}
					if err := s.Plugins.Enable(id); err != nil {
						return "", err
					}
					s.auditMCP("plugin.enable", id+" (via MCP)")
					return jstr(map[string]any{"ok": true, "id": id, "enabled": true}), nil
				case "disable":
					if err := needID(); err != nil {
						return "", err
					}
					if err := s.Plugins.Disable(id); err != nil {
						return "", err
					}
					s.auditMCP("plugin.disable", id+" (via MCP)")
					return jstr(map[string]any{"ok": true, "id": id, "enabled": false}), nil
				case "install_github":
					url, _ := args["url"].(string)
					url = strings.TrimSpace(url)
					if url == "" {
						return "", fmt.Errorf("install_github 需要 url")
					}
					data, source, err := plugin.DownloadGitHubZip(url)
					if err != nil {
						return "", err
					}
					newID, err := s.Plugins.InstallGitHub(data, url)
					if err != nil {
						return "", err
					}
					s.auditMCP("plugin.install", newID+" <- "+source+" (via MCP)")
					return jstr(map[string]any{"ok": true, "id": newID, "source": source, "hint": i18n.L("plugin.admin.error.approval_hint", nil)}), nil
				case "uninstall":
					if err := needID(); err != nil {
						return "", err
					}
					if err := s.Plugins.Uninstall(id); err != nil {
						return "", err
					}
					s.auditMCP("plugin.uninstall", id+" (via MCP)")
					return jstr(map[string]any{"ok": true, "id": id}), nil
				default:
					return "", fmt.Errorf("未知 action: %s", action)
				}
			},
		})
	}

	// 域级 action 工具按功能组收纳，插件工具按 plugin:<id> 组收纳，
	// 统一经 expand_tools / call_tool 使用。
	mcp.RegisterMetaTools(s.MCPReg)
	s.registerMCPOpsTools()
	s.registerWafMCPTools()
	s.registerHostDefenseMCPTools()
	// 内置运维 Agent 能力（记忆/知识库/子代理/host_exec/外部 MCP 管理）以无会话方式
	// 注册给外部 /mcp 使用；todo_write / ask_user 是会话交互专用，不在此列。
	if s.OpsAgent != nil {
		s.OpsAgent.RegisterMCPTools(s.MCPReg)
	}
}

// pfBool 兼容 MCP 客户端把布尔参数传成 true/false 字符串或 1/0。
func pfBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	}
	return false
}

// auditMCP MCP 工具的写操作留痕（无 HTTP 上下文，IP 记为 mcp 以区分来源）。
func (s *Server) auditMCP(action, detail string) {
	s.db.Create(&model.AuditLog{Time: timeNow(), Action: action, Detail: detail, IP: "mcp"})
}

// normalizeKeyScope 仅接受 read/write/admin，空或非法值统一按最小权限 read 处理。
func normalizeKeyScope(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "write" || s == "admin" {
		return s
	}
	return "read"
}

// redactMCPArgs 工具参数脱敏：密码/私钥/Token 一律 ***；文件内容只记长度与哈希。
func redactMCPArgs(args map[string]any) string {
	b, err := json.Marshal(sanitizeMCPValue(args, 0))
	if err != nil {
		return "{}"
	}
	s := string(b)
	if len(s) > 2000 {
		s = s[:2000] + "…"
	}
	return s
}

func sanitizeMCPValue(v any, depth int) any {
	if depth > 4 {
		return "…"
	}
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			lk := strings.ToLower(k)
			switch {
			case isSecretKey(lk):
				out[k] = "***"
			case lk == "content" || lk == "body" || lk == "conf":
				if str, ok := val.(string); ok {
					out[k] = fmt.Sprintf("<%d bytes sha256:%s>", len(str), pkg.SHA256Hex(str)[:8])
				} else {
					out[k] = sanitizeMCPValue(val, depth+1)
				}
			default:
				out[k] = sanitizeMCPValue(val, depth+1)
			}
		}
		return out
	case []any:
		if len(x) > 20 {
			x = x[:20]
		}
		out := make([]any, 0, len(x))
		for _, item := range x {
			out = append(out, sanitizeMCPValue(item, depth+1))
		}
		return out
	case string:
		if len(x) > 200 {
			return x[:200] + "…"
		}
		return x
	default:
		return x
	}
}

func isSecretKey(k string) bool {
	for _, s := range []string{"password", "passphrase", "privatekey", "private_key", "token", "secret", "apikey", "api_key", "authorization", "keypem", "key_pem"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}
