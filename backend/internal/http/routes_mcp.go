package httpapi

import (
	"bytes"
	"context"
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

	"github.com/docker/docker/pkg/stdcopy"
	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/backup"
	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/opsagent"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
	sitePkg "zjpanel/backend/internal/site"
	"zjpanel/backend/internal/update"
	"zjpanel/backend/internal/waf"
	sdk "zjpanel/backend/sdk/plugin"
)

const pluginPasswordMask = "********"

// ===================== MCP（聚合端点 + API Key 管理） =====================

func (s *Server) registerMCPRoutes() {
	// /mcp：唯一对外 MCP 端点（API Key 鉴权；核心工具 + 插件工具聚合）
	// API Key 校验缓存：agent 客户端高频轮询时避免每请求全表扫；
	// last_used_at 至多每分钟同步一次。TTL 60 秒，删除 Key 时主动清空缓存保证即时吊销。
	type keyEntry struct {
		validUntil, lastSync time.Time
		id                   uint
		name, scope          string
		auto                 bool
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
			id: rec.ID, name: rec.Name, scope: normalizeKeyScope(rec.Scope), auto: rec.Auto,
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
			caller = mcp.Caller{KeyID: entry.id, KeyName: entry.name, Scope: entry.scope, Auto: entry.auto}
			needSync = sync
		} else {
			var keys []model.ApiKey
			s.db.Find(&keys)
			hit := false
			for i := range keys {
				if subtle.ConstantTimeCompare([]byte(keyHash), []byte(keys[i].Hash)) == 1 {
					hit = true
					caller = mcp.Caller{KeyID: keys[i].ID, KeyName: keys[i].Name, Scope: normalizeKeyScope(keys[i].Scope), Auto: keys[i].Auto}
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
	g.POST("/keys/:id/auto", func(c *gin.Context) {
		var req struct {
			Auto bool `json:"auto"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "mcp.error.invalid_body", nil)
			return
		}
		id := idParam(c)
		if err := s.db.Model(&model.ApiKey{}).Where("id = ?", id).Update("auto", req.Auto).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "mcp.error.key_update_failed", err)
			return
		}
		keyCacheClear()
		s.audit(c, "mcp.key.auto", fmt.Sprintf("id=%d auto=%v", id, req.Auto))
		c.JSON(http.StatusOK, gin.H{"ok": true, "id": id, "auto": req.Auto})
	})
	g.POST("/keys", func(c *gin.Context) {
		var req struct {
			Name  string `json:"name"`
			Scope string `json:"scope"`
			Auto  bool   `json:"auto"`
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
		rec := model.ApiKey{Name: req.Name, Prefix: plain[:10], Hash: pkg.SHA256Hex(plain), Scope: scope, Auto: req.Auto, CreatedAt: pkg.Now()}
		if err := s.db.Create(&rec).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "mcp.error.key_create_failed", err)
			return
		}
		s.audit(c, "mcp.key.create", fmt.Sprintf("%s scope=%s auto=%v", req.Name, scope, req.Auto))
		c.JSON(http.StatusOK, gin.H{"id": rec.ID, "name": rec.Name, "scope": scope, "auto": rec.Auto, "key": plain,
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
				"category": t.Category, "legacy": t.Legacy,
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
		id, err := s.Plugins.InstallZip(data)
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
		id, err := s.Plugins.InstallZip(data)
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
			var rec model.PluginSetting
			if err := s.db.Where("plugin_id = ? AND key = ?", id, sd.Key).First(&rec).Error; err == nil {
				if sd.Type == "password" && rec.Value != "" {
					values[sd.Key] = pluginPasswordMask
				} else {
					values[sd.Key] = rec.Value
				}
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

// savePluginSettingsValues 保存插件设置并重启插件使其生效。
// password 字段收到掩码占位时保留既有密文；空字符串表示清空。
func (s *Server) savePluginSettingsValues(id string, req map[string]string) error {
	if !plugin.ValidID(id) {
		return fmt.Errorf("非法插件 ID")
	}
	pwdKeys := map[string]bool{}
	found := false
	for _, p := range s.Plugins.List() {
		if p.ID != id {
			continue
		}
		found = true
		for _, sd := range p.Settings {
			if sd.Type == "password" {
				pwdKeys[sd.Key] = true
			}
		}
	}
	if !found {
		return fmt.Errorf("插件不存在: %s", id)
	}
	for k, v := range req {
		if pwdKeys[k] {
			if v == pluginPasswordMask {
				continue // 未修改密码：保留既有密文
			}
			if v != "" && s.box != nil {
				v = s.box.SealCtx(pkg.CtxPluginSetting(id, k), v)
			}
		}
		var rec model.PluginSetting
		if err := s.db.Where("plugin_id = ? AND key = ?", id, k).First(&rec).Error; err != nil {
			s.db.Create(&model.PluginSetting{PluginID: id, Key: k, Value: v})
		} else {
			s.db.Model(&rec).Update("value", v)
		}
	}
	// 设置变更：重启插件以生效
	_ = s.Plugins.Disable(id)
	_ = s.Plugins.Enable(id)
	return nil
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
	// regMut 处置类工具：AI 运维智能体的「仅观察/执行前确认」模式依赖此标注做过滤与拦截
	regMut := func(name, desc string, schema map[string]any, h func(args map[string]any) (string, error)) {
		_ = s.MCPReg.Register(&mcp.Tool{Name: name, Description: desc, InputSchema: schema, Handler: h, Owner: "core", Mutating: true})
	}
	// 文件读写编辑：默认面板本机，hostId 指定远端主机（Agent 窗口读取 / SFTP）。read_file 同时支持
	// 文本窗口分页、tail、目录清单与图片（路径或 URL），返回紧凑 JSON。
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:        "read_file",
		Description: "读取文件（按需只读窗口，不整文件搬）：文本用 offsetBytes/nextOffsetBytes 分页、tailLines 看日志末尾；path 传目录时返回条目清单（Windows/macOS 没有 ls，用它列目录）；图片按路径或 URL 读取并压缩；返回紧凑 JSON（fileBytes/startByte/endByte/truncated/nextOffsetBytes/content）",
		InputSchema: opsagent.ReadFileSchema(),
		RichHandler: s.OpsAgent.ToolReadFile,
		Owner:       "core",
	})
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:        "write_file",
		Description: "写入文件（默认覆盖，可 append）：自动创建父目录，mode 可指定权限；返回 {ok,path,bytes,append}",
		InputSchema: opsagent.WriteFileSchema(),
		RichHandler: s.OpsAgent.ToolWriteFile,
		Owner:       "core",
		Mutating:    true,
	})
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:        "edit_file",
		Description: "精确编辑文本文件：old_string 唯一匹配后替换为 new_string；多处匹配需 replace_all=true；返回 {ok,path,replacements,bytes}",
		InputSchema: opsagent.EditFileSchema(),
		RichHandler: s.OpsAgent.ToolEditFile,
		Owner:       "core",
		Mutating:    true,
	})
	reg("panel_notify", "发送一条面板统一通知（站内信必发；邮件按类型订阅设置发送）",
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
			// 证书临期：30 天内到期的任务数（与 list_cert_tasks 的 daysLeft 口径一致）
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
	reg("list_sites", "列出全部站点（状态/延迟/维护开关）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			list, err := s.Sites.List()
			if err != nil {
				return "", err
			}
			checks := s.Check.All()
			out := []map[string]any{}
			for _, it := range list {
				m := map[string]any{"id": it.ID, "domain": it.Domain, "type": it.Type, "upstream": it.Upstream, "ssl": it.SSL, "maintenance": it.Maintenance}
				if ci, ok := checks[it.Domain]; ok {
					m["status"], m["latencyMs"] = ci.Status, ci.LatencyMs
				}
				out = append(out, m)
			}
			return jstr(out), nil
		})
	regMut("create_proxy_site", "创建反向代理站点（写入 nginx conf 并启用）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"domain":   map[string]any{"type": "string", "description": "站点域名"},
				"upstream": map[string]any{"type": "string", "description": "反代目标 127.0.0.1:端口"},
			},
			"required": []string{"domain", "upstream"},
		},
		func(args map[string]any) (string, error) {
			domain, _ := args["domain"].(string)
			upstream, _ := args["upstream"].(string)
			siteRec, err := s.Sites.Create(sitePkg.SaveReq{Domain: domain, Type: "proxy", Upstream: upstream})
			if err != nil {
				return "", err
			}
			return "站点已创建: " + siteRec.Domain + " → " + upstream, nil
		})
	regMut("toggle_site", "切换站点状态（enable|disable|maintenance）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"siteId": map[string]any{"type": "integer", "description": "站点 ID"},
				"state":  map[string]any{"type": "string", "description": "enable | disable | maintenance", "enum": []string{"enable", "disable", "maintenance"}},
			},
			"required": []string{"siteId", "state"},
		},
		func(args map[string]any) (string, error) {
			state, _ := args["state"].(string)
			if err := s.Sites.SetState(uint(numOf(args["siteId"])), state); err != nil {
				return "", err
			}
			return "站点状态已切换为 " + state, nil
		})
	reg("nginx_test_reload", "测试 nginx 配置并重载",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			out, err := s.Nginx.Reload()
			if err != nil {
				return out, err
			}
			return "nginx 配置测试通过并已重载", nil
		})
	reg("list_containers", "列出 Docker 容器",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			list, err := s.Docker.ContainersList()
			if err != nil {
				return "", err
			}
			return jstr(list), nil
		})
	regMut("container_action", "容器操作（start|stop|restart|remove）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"containerId": map[string]any{"type": "string"},
				"action":      map[string]any{"type": "string", "enum": []string{"start", "stop", "restart", "remove"}},
			},
			"required": []string{"containerId", "action"},
		},
		func(args map[string]any) (string, error) {
			cid, _ := args["containerId"].(string)
			action, _ := args["action"].(string)
			if _, err := s.Docker.ContainerAction(cid, action); err != nil {
				return "", err
			}
			return "容器 " + cid + " 已执行 " + action, nil
		})
	reg("container_recent_logs", "获取容器最近日志",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"containerId": map[string]any{"type": "string"},
				"tail":        map[string]any{"type": "integer", "description": "行数，默认 100"},
			},
			"required": []string{"containerId"},
		},
		func(args map[string]any) (string, error) {
			cid, _ := args["containerId"].(string)
			tail := "100"
			if t := int(numOf(args["tail"])); t > 0 {
				tail = fmt.Sprintf("%d", t)
			}
			r, tty, err := s.Docker.ContainerLogsHandle(cid, false, tail)
			if err != nil {
				return "", err
			}
			defer r.Close()
			var buf bytes.Buffer
			if tty {
				_, _ = io.Copy(&buf, r)
			} else {
				_, _ = stdcopy.StdCopy(&buf, &buf, r)
			}
			return buf.String(), nil
		})
	reg("get_metrics", "获取服务器实时指标",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			return jstr(s.Metrics.Snapshot()), nil
		})
	reg("list_cert_tasks", "列出证书任务与到期状态",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			var list []model.CertTask
			s.db.Order("id").Find(&list)
			out := []map[string]any{}
			for _, t := range list {
				m := map[string]any{"id": t.ID, "name": t.Name, "domains": t.DomainList(), "enabled": t.Enabled}
				if info := s.Cert.LatestCert(t.ID); info != nil {
					m["notAfter"] = info.NotAfter.Format("2006-01-02")
					m["daysLeft"] = int(time.Until(info.NotAfter).Hours() / 24)
				}
				out = append(out, m)
			}
			return jstr(out), nil
		})
	regMut("run_cert_task", "立即执行证书任务（申请+部署）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"taskId": map[string]any{"type": "integer"},
				"force":  map[string]any{"type": "boolean", "description": "未到期也强制续签"},
			},
			"required": []string{"taskId"},
		},
		func(args map[string]any) (string, error) {
			runID, err := s.Cert.RunTask(uint(numOf(args["taskId"])), args["force"] == true)
			if err != nil {
				return fmt.Sprintf("任务失败（runId=%d）", runID), err
			}
			return fmt.Sprintf("任务执行成功（runId=%d）", runID), nil
		})
	reg("compose_projects", "列出已导入的 docker-compose 项目",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			list, err := s.Compose.ListProjects()
			if err != nil {
				return "", err
			}
			return jstr(list), nil
		})
	regMut("compose_action", "compose 项目操作（up|down|restart）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"projectId": map[string]any{"type": "integer"},
				"file":      map[string]any{"type": "string", "description": "compose 文件名（空 = 一级）"},
				"action":    map[string]any{"type": "string", "enum": []string{"up", "down", "restart"}},
			},
			"required": []string{"projectId", "action"},
		},
		func(args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			file, _ := args["file"].(string)
			out, err := s.Compose.Action(uint(numOf(args["projectId"])), file, action)
			if err != nil {
				return out, err
			}
			return "compose " + action + " 完成", nil
		})
	// ---- 主机管理（与 HTTP API 共用同一套模型与审计；只读优先） ----
	reg("host_list", "列出全部主机及 Agent 状态（在线/离线/版本/是否落后）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			var hosts []model.SshHost
			s.db.Order("local desc, id").Find(&hosts)
			out := []map[string]any{}
			for _, h := range hosts {
				out = append(out, map[string]any{
					"id": h.ID, "name": h.Name, "host": h.Host, "port": h.Port,
					"local": h.Local, "group": h.Group,
					"agentStatus": h.AgentStatus, "agentVersion": h.AgentVersion,
					"online": s.Agent.Online(h.ID), "claimed": h.Claimed,
					"outdated": agent.VersionNewer(buildinfo.Version, h.AgentVersion),
					"lastSeen": h.AgentLastSeen,
					"os":       h.OS, "osName": h.OSName, "osVersion": h.OSVersion, "osArch": h.OSArch,
					"kernel": h.Kernel, "deviceModel": h.DeviceModel, "caps": h.AgentCaps,
				})
			}
			return jstr(out), nil
		})
	reg("host_metrics", "获取某台主机的实时指标（负载/内存/磁盘/连接/端口）",
		map[string]any{
			"type":       "object",
			"properties": map[string]any{"hostId": map[string]any{"type": "integer"}},
			"required":   []string{"hostId"},
		},
		func(args map[string]any) (string, error) {
			id := uint(numOf(args["hostId"]))
			m := s.Agent.LatestMetrics(id)
			if m == nil {
				return jstr(map[string]any{"online": s.Agent.Online(id), "metrics": nil}), nil
			}
			return jstr(map[string]any{"online": true, "metrics": m}), nil
		})
	reg("host_events", "获取某台主机最近的 Agent 事件（上线/指令/审计）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId": map[string]any{"type": "integer"},
				"limit":  map[string]any{"type": "integer", "description": "默认 20"},
			},
			"required": []string{"hostId"},
		},
		func(args map[string]any) (string, error) {
			limit := int(numOf(args["limit"]))
			if limit <= 0 {
				limit = 20
			}
			return jstr(localizeHostEvents(s.Agent.RecentEvents(uint(numOf(args["hostId"])), limit), i18n.LastSeen())), nil
		})
	reg("host_check", "对某台主机执行一次防御基线检查（只读审计，不改系统配置，结果落库）。kind: ssh=SSH 基线 accounts=账号 persistence=持久化 exposure=暴露面 webshell=后门特征",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId": map[string]any{"type": "integer", "description": "主机 ID"},
				"kind":   map[string]any{"type": "string", "enum": agent.AuditKinds, "description": "检查类型，默认 ssh"},
			},
			"required": []string{"hostId"},
		},
		func(args map[string]any) (string, error) {
			kind, _ := args["kind"].(string)
			if kind == "" {
				kind = "ssh"
			}
			payload, err := s.Agent.Audit(uint(numOf(args["hostId"])), kind)
			if err != nil {
				return "", err
			}
			return jstr(payload), nil
		})
	reg("host_firewall_status", "获取某台主机的防火墙状态与封禁列表（nftables 独立表 inet zjpanel）",
		map[string]any{
			"type":       "object",
			"properties": map[string]any{"hostId": map[string]any{"type": "integer", "description": "主机 ID"}},
			"required":   []string{"hostId"},
		},
		func(args map[string]any) (string, error) {
			st, err := s.Agent.FirewallState(uint(numOf(args["hostId"])))
			if err != nil {
				return "", err
			}
			return jstr(st.Agent), nil
		})
	regMut("host_ban_ip", "在某台主机的防火墙上封禁一个 IPv4/IPv6 地址（带 TTL，到期自动解封）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId":  map[string]any{"type": "integer", "description": "主机 ID"},
				"ip":      map[string]any{"type": "string", "description": "要封禁的 IPv4 地址"},
				"seconds": map[string]any{"type": "integer", "description": "封禁时长秒数，默认 3600"},
			},
			"required": []string{"hostId", "ip"},
		},
		func(args map[string]any) (string, error) {
			id := uint(numOf(args["hostId"]))
			ip, _ := args["ip"].(string)
			seconds := int(numOf(args["seconds"]))
			if seconds <= 0 {
				seconds = 3600
			}
			msg, err := s.Agent.BanIP(id, ip, seconds)
			if err != nil {
				return "", err
			}
			s.auditMCP("host.ban."+ip, fmt.Sprintf("host=%d seconds=%d", id, seconds))
			return msg, nil
		})
	regMut("host_unban_ip", "解除某台主机防火墙上的 IPv4/IPv6 封禁",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId": map[string]any{"type": "integer", "description": "主机 ID"},
				"ip":     map[string]any{"type": "string", "description": "要解封的 IPv4 地址"},
			},
			"required": []string{"hostId", "ip"},
		},
		func(args map[string]any) (string, error) {
			id := uint(numOf(args["hostId"]))
			ip, _ := args["ip"].(string)
			msg, err := s.Agent.UnbanIP(id, ip)
			if err != nil {
				return "", err
			}
			s.auditMCP("host.unban."+ip, fmt.Sprintf("host=%d", id))
			return msg, nil
		})

	// ---- 端口转发（只读清单 + 处置类新增/启停/删除；与 HTTP API 共用 panel.Service） ----
	pfCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 20*time.Second)
	}
	pfStr := func(args map[string]any, key, def string) string {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	reg("list_port_forwards", "列出端口转发配置与运行状态（监听/目标/来源 CIDR/连接与流量/revision）。hostId 省略时列出全部主机",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId": map[string]any{"type": "integer", "description": "主机 ID；省略则列出全部"},
			},
		},
		func(args map[string]any) (string, error) {
			if s.PortForward == nil {
				return "", fmt.Errorf("端口转发服务未装配")
			}
			ctx, cancel := pfCtx()
			defer cancel()
			hostID := uint(numOf(args["hostId"]))
			if hostID > 0 {
				view, err := s.PortForward.List(ctx, hostID)
				if err != nil {
					return "", err
				}
				return jstr(view), nil
			}
			var hosts []model.SshHost
			s.db.Order("local desc, id").Find(&hosts)
			out := []map[string]any{}
			for _, h := range hosts {
				view, err := s.PortForward.List(ctx, h.ID)
				if err != nil {
					out = append(out, map[string]any{"hostId": h.ID, "name": h.Name, "error": err.Error()})
					continue
				}
				out = append(out, map[string]any{"hostId": h.ID, "name": h.Name, "view": view})
			}
			return jstr(out), nil
		})
	regMut("create_port_forward", "在指定主机创建一条 TCP/UDP 端口转发并立即下发（Agent 需 v1.0.69+；本机映射由面板进程监听）。高危公网暴露配置需显式 riskAck=true",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId":                     map[string]any{"type": "integer", "description": "主机 ID"},
				"name":                       map[string]any{"type": "string", "description": "名称，可空"},
				"listenAddr":                 map[string]any{"type": "string", "description": "监听地址：0.0.0.0 / :: / 指定 IP，默认 0.0.0.0"},
				"listenPort":                 map[string]any{"type": "integer", "description": "监听端口 1-65535"},
				"protocol":                   map[string]any{"type": "string", "enum": []string{"tcp", "udp", "both"}, "description": "默认 tcp"},
				"targetAddr":                 map[string]any{"type": "string", "description": "目标地址，支持 127.0.0.1，默认 127.0.0.1"},
				"targetPort":                 map[string]any{"type": "integer", "description": "目标端口 1-65535"},
				"sourceCidrs":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "允许来源 CIDR/IP；空=不限制。会下沉 nftables 内核态"},
				"maxConns":                   map[string]any{"type": "integer", "description": "最大并发连接，0=不限"},
				"proxyProtocol":              map[string]any{"type": "string", "enum": []string{"none", "v1", "v2"}, "description": "TCP PROXY protocol，默认 none"},
				"dropExistingOnTargetChange": map[string]any{"type": "boolean", "description": "目标变更时断开存量 TCP 连接"},
				"riskAck":                    map[string]any{"type": "boolean", "description": "高危暴露确认；未确认会被拒绝"},
				"allowReservedPort":          map[string]any{"type": "boolean", "description": "允许占用 80/443/9000/9100/2022 等保留端口"},
			},
			"required": []string{"hostId", "listenPort", "targetPort"},
		},
		func(args map[string]any) (string, error) {
			if s.PortForward == nil {
				return "", fmt.Errorf("端口转发服务未装配")
			}
			hostID := uint(numOf(args["hostId"]))
			enabled := true
			if v, ok := args["enabled"].(bool); ok {
				enabled = v
			}
			req := portforwardpanel.CreateRequest{
				Name:                       pfStr(args, "name", ""),
				Enabled:                    &enabled,
				ListenAddr:                 pfStr(args, "listenAddr", "0.0.0.0"),
				ListenPort:                 int(numOf(args["listenPort"])),
				Protocol:                   pfStr(args, "protocol", "tcp"),
				TargetAddr:                 pfStr(args, "targetAddr", "127.0.0.1"),
				TargetPort:                 int(numOf(args["targetPort"])),
				SourceCIDRs:                pfStringList(args["sourceCidrs"]),
				MaxConns:                   int(numOf(args["maxConns"])),
				ProxyProtocol:              pfStr(args, "proxyProtocol", "none"),
				DropExistingOnTargetChange: pfBool(args["dropExistingOnTargetChange"]),
				RiskAck:                    pfBool(args["riskAck"]),
				AllowReservedPort:          pfBool(args["allowReservedPort"]),
			}
			ctx, cancel := pfCtx()
			defer cancel()
			item, err := s.PortForward.Create(ctx, hostID, req)
			if err != nil {
				return "", err
			}
			s.auditMCP("host.portforward.create", fmt.Sprintf("host=%d id=%d listen=%s:%d target=%s:%d riskAck=%v",
				hostID, item.ID, item.ListenAddr, item.ListenPort, item.TargetAddr, item.TargetPort, req.RiskAck))
			return jstr(item), nil
		})
	regMut("toggle_port_forward", "启用/停用一条端口转发并立即下发（停用会关闭监听）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId": map[string]any{"type": "integer", "description": "主机 ID"},
				"id":     map[string]any{"type": "integer", "description": "端口转发 ID"},
			},
			"required": []string{"hostId", "id"},
		},
		func(args map[string]any) (string, error) {
			if s.PortForward == nil {
				return "", fmt.Errorf("端口转发服务未装配")
			}
			hostID, fid := uint(numOf(args["hostId"])), uint(numOf(args["id"]))
			ctx, cancel := pfCtx()
			defer cancel()
			item, err := s.PortForward.Toggle(ctx, hostID, fid)
			if err != nil {
				return "", err
			}
			s.auditMCP("host.portforward.toggle", fmt.Sprintf("host=%d id=%d enabled=%v", hostID, fid, item.Enabled))
			return jstr(item), nil
		})
	regMut("delete_port_forward", "删除一条端口转发并立即下发（监听随即关闭）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hostId": map[string]any{"type": "integer", "description": "主机 ID"},
				"id":     map[string]any{"type": "integer", "description": "端口转发 ID"},
			},
			"required": []string{"hostId", "id"},
		},
		func(args map[string]any) (string, error) {
			if s.PortForward == nil {
				return "", fmt.Errorf("端口转发服务未装配")
			}
			hostID, fid := uint(numOf(args["hostId"])), uint(numOf(args["id"]))
			ctx, cancel := pfCtx()
			defer cancel()
			if err := s.PortForward.Delete(ctx, hostID, fid); err != nil {
				return "", err
			}
			s.auditMCP("host.portforward.delete", fmt.Sprintf("host=%d id=%d", hostID, fid))
			return jstr(map[string]any{"ok": true, "hostId": hostID, "id": fid}), nil
		})

	// ---- 安全中心（与 HTTP API 共用同一套 service 与数据；处置类操作留审计） ----
	reg("security_overview", "获取安全中心态势快照（RPS/错误率/健康分/Top IP 与国家/路径/活跃严重事件/生效策略）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			return jstr(s.Security.Latest()), nil
		})
	reg("security_events", "获取最近安全事件流（告警/自动封禁/严重命中等，新→旧）",
		map[string]any{
			"type":       "object",
			"properties": map[string]any{"limit": map[string]any{"type": "integer", "description": "条数，默认 50，上限 200"}},
		},
		func(args map[string]any) (string, error) {
			limit := int(numOf(args["limit"]))
			if limit <= 0 {
				limit = 50
			}
			if limit > 200 {
				limit = 200
			}
			return jstr(s.Security.RecentEvents(limit)), nil
		})
	regMut("security_block_ip", "在面板安全策略中封禁一个 IP 或 CIDR（下发 nginx，TTL 到期自动解封）。minutes 缺省 60，0 表示永久",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"value":   map[string]any{"type": "string", "description": "IP 或 CIDR"},
				"minutes": map[string]any{"type": "integer", "description": "封禁时长（分钟），缺省 60；0=永久封禁"},
				"reason":  map[string]any{"type": "string", "description": "封禁原因（进审计与策略备注）"},
			},
			"required": []string{"value"},
		},
		func(args map[string]any) (string, error) {
			value, _ := args["value"].(string)
			minutes := int(numOf(args["minutes"]))
			if minutes < 0 {
				minutes = 60
			}
			reason, _ := args["reason"].(string)
			if err := s.Security.BlockIP(value, minutes, reason, false); err != nil {
				return "", err
			}
			s.auditMCP("security.block.ip", fmt.Sprintf("%s minutes=%d reason=%s", value, minutes, reason))
			if minutes > 0 {
				return "已封禁 " + value + "（" + fmt.Sprintf("%d 分钟", minutes) + "）", nil
			}
			return "已永久封禁 " + value, nil
		})
	regMut("security_unblock_ip", "解除面板安全策略中的 IP/CIDR 封禁",
		map[string]any{
			"type":       "object",
			"properties": map[string]any{"value": map[string]any{"type": "string", "description": "IP 或 CIDR"}},
			"required":   []string{"value"},
		},
		func(args map[string]any) (string, error) {
			value, _ := args["value"].(string)
			if err := s.Security.UnblockIP(value); err != nil {
				return "", err
			}
			s.auditMCP("security.unblock.ip", value)
			return "已解封 " + value, nil
		})

	// ---- WAF（规则引擎只读视图；规则增改不暴露给 MCP） ----
	if s.WAF != nil {
		reg("waf_stats", "获取 WAF 统计（开关/模式/规则数/最近命中与近一小时 Top 命中 IP、规则）",
			map[string]any{"type": "object", "properties": map[string]any{}},
			func(args map[string]any) (string, error) {
				return jstr(s.WAF.Stat()), nil
			})
		reg("waf_recent_hits", "查询 WAF 最近命中日志（可按 IP/分类/规则/站点过滤）",
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit":    map[string]any{"type": "integer", "description": "条数，默认 100，上限 500"},
					"ip":       map[string]any{"type": "string", "description": "按来源 IP 过滤"},
					"category": map[string]any{"type": "string", "description": "按攻击分类过滤（如 sqli/xss/rce）"},
					"ruleId":   map[string]any{"type": "string", "description": "按规则 ID 过滤"},
					"site":     map[string]any{"type": "string", "description": "按站点过滤"},
				},
			},
			func(args map[string]any) (string, error) {
				limit := int(numOf(args["limit"]))
				ip, _ := args["ip"].(string)
				category, _ := args["category"].(string)
				ruleID, _ := args["ruleId"].(string)
				siteName, _ := args["site"].(string)
				return jstr(s.WAF.Hits(waf.HitFilter{
					IP: ip, Category: category, RuleID: ruleID, Site: siteName, Limit: limit,
				})), nil
			})
	}

	// ---- 备份与云同步（查询与生成；恢复/删除不做 MCP 入口，危险写操作留给面板） ----
	reg("backup_items", "列出可备份项清单（backup_create 的 items 合法取值及说明）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			return jstr(map[string]any{"items": backup.ItemMetas(i18n.LastSeen())}), nil
		})
	reg("backup_list", "列出本地备份包（名称/大小/包含项/是否加密/是否已同步远程）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			list, err := s.Backup.List()
			if err != nil {
				return "", err
			}
			return jstr(map[string]any{"list": list}), nil
		})
	reg("backup_create", "生成一份备份包（异步任务，立即返回 jobId；items 为空表示完整配置迁移）。用 backup_status 查进度",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"items": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "要备份的项（合法取值见 backup_items）；缺省=完整备份",
				},
			},
		},
		func(args map[string]any) (string, error) {
			raw, _ := args["items"].([]any)
			items := make([]string, 0, len(raw))
			for _, v := range raw {
				if str, ok := v.(string); ok && str != "" {
					items = append(items, str)
				}
			}
			job, err := s.Backup.StartBuild(items, backup.TriggerManual)
			if err != nil {
				return "", err
			}
			s.auditMCP("backup.create", job.Target+" (via MCP)")
			return jstr(map[string]any{"ok": true, "jobId": job.ID, "hint": "调用 backup_status 查询进度"}), nil
		})
	reg("backup_status", "查询最近一次备份/上传/下载任务的状态与最后若干行日志",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			jb := s.Backup.LatestJob()
			if jb == nil {
				return jstr(map[string]any{"job": nil}), nil
			}
			v := jb.View(0)
			if len(v.Lines) > 10 {
				v.Lines = v.Lines[len(v.Lines)-10:] // 只回最后 10 行，避免长日志撑爆上下文
			}
			return jstr(map[string]any{"job": v}), nil
		})
	reg("backup_schedule", "查看定时备份配置与远程云存储状态（只读；远程凭据不回显）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		func(args map[string]any) (string, error) {
			return jstr(map[string]any{"schedule": s.Backup.ScheduleView(), "remote": s.Backup.RemoteConfigView()}), nil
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
					"confirm": map[string]any{
						"type": "boolean", "description": "危险操作（install_github/uninstall）必须显式传 true",
					},
				},
				"required": []string{"action"},
			},
			Owner: "core", Category: "plugin", Mutating: true,
			Actions: map[string]mcp.ActionSpec{
				"list":           {Desc: "列出全部插件、运行状态与继承 MCP 同步状态"},
				"get_config":     {Desc: "读取插件设置定义与当前值（password 掩码）"},
				"set_config":     {Mutating: true, Scope: "write", Desc: "保存插件配置并重启插件"},
				"enable":         {Mutating: true, Scope: "write", Desc: "启用插件"},
				"disable":        {Mutating: true, Scope: "write", Desc: "停用插件"},
				"install_github": {Mutating: true, Destructive: true, LongRunning: true, Scope: "admin", Desc: "从 GitHub 安装插件（会执行插件代码）"},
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
				// 危险动作必须显式 confirm=true：Schema 里已声明，这里强制校验，
				// 否则 AI 可以不经用户确认直接安装（会执行插件代码）或卸载插件。
				needConfirm := func() error {
					if !pfBool(args["confirm"]) {
						return fmt.Errorf("action=%s 是危险操作，必须显式传 confirm=true（安装会执行插件代码，卸载不可逆）", action)
					}
					return nil
				}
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
					if err := needConfirm(); err != nil {
						return "", err
					}
					url, _ := args["url"].(string)
					url = strings.TrimSpace(url)
					if url == "" {
						return "", fmt.Errorf("install_github 需要 url")
					}
					data, source, err := plugin.DownloadGitHubZip(url)
					if err != nil {
						return "", err
					}
					newID, err := s.Plugins.InstallZip(data)
					if err != nil {
						return "", err
					}
					s.auditMCP("plugin.install", newID+" <- "+source+" (via MCP)")
					return jstr(map[string]any{"ok": true, "id": newID, "source": source, "hint": "已安装但未启用；用 action=enable 启用"}), nil
				case "uninstall":
					if err := needID(); err != nil {
						return "", err
					}
					if err := needConfirm(); err != nil {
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

	// v1.2：旧工具保留 /mcp 兼容入口，内置 Agent 切换到 7 个域级 action 工具。
	// 插件工具按 plugin:<id> 组收纳，统一经 expand_tools / call_tool 使用。
	mcp.RegisterMetaTools(s.MCPReg)
	s.markLegacyMCPTools()
	s.registerMCPOpsTools()
}

// pfStringList 兼容 MCP 客户端把 CIDR 列表传成数组或逗号/空白分隔字符串。
func pfStringList(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return strings.FieldsFunc(v, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n'
		})
	}
	return nil
}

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

// normalizeKeyScope 存量 Key 空 scope 按 admin 兼容；非法值按 read 降级。
func normalizeKeyScope(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "read", "write", "admin":
		return strings.ToLower(strings.TrimSpace(s))
	case "":
		return "admin"
	default:
		return "read"
	}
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
