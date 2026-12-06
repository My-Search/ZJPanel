package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/opsagent"
)

// registerOpsAgentRoutes AI 运维智能体：会话 CRUD / 消息与确认 / 模型与 Agent 配置 / 记忆管理。
// 会话的执行在后端 runner（页面刷新不中断）；前端经 WS 主题 opsagent 收消息与状态帧。
func (s *Server) registerOpsAgentRoutes() {
	g := s.r.Group("/api/opsagent", s.auth.Require())

	// ---- 图片附件：上传即压缩落盘；前端粘贴/选择图片后先上传，发送时只带 attachmentIds ----
	g.POST("/attachments", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(opsagent.MaxImageInputBytes+1<<20))
		fh, err := c.FormFile("file")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "file 必填"})
			return
		}
		src, err := fh.Open()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "打开上传文件失败"})
			return
		}
		defer src.Close()
		data, err := io.ReadAll(io.LimitReader(src, int64(opsagent.MaxImageInputBytes)+1))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "读取上传文件失败"})
			return
		}
		if len(data) > opsagent.MaxImageInputBytes {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("图片超过 %dMB，请先裁剪", opsagent.MaxImageInputBytes/1024/1024)})
			return
		}
		sessionID, _ := strconv.ParseUint(c.PostForm("sessionId"), 10, 64)
		if sessionID > 0 {
			if _, err := s.OpsAgent.GetSession(uint(sessionID)); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "会话不存在"})
				return
			}
		}
		a, err := s.OpsAgent.SaveImageAttachment(uint(sessionID), "user", fh.Filename, fh.Header.Get("Content-Type"), data)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"attachment": opsagent.AttachmentRef(a)})
	})
	g.GET("/attachments/:id", func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "附件 ID 非法"})
			return
		}
		a, err := s.OpsAgent.GetAttachment(uint(id))
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "附件不存在"})
			return
		}
		p := a.Path
		if c.Query("variant") == "thumb" && a.ThumbPath != "" {
			p = a.ThumbPath
			c.Header("Content-Type", "image/jpeg")
		} else {
			c.Header("Content-Type", a.MimeType)
		}
		c.Header("Cache-Control", "private, max-age=3600")
		c.File(p)
	})

	// ---- 会话 ----
	g.POST("/sessions", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		var req struct {
			Message         string `json:"message"`
			HostID          uint   `json:"hostId"`
			DefenseMode     string `json:"defenseMode"`     // 会话级防御模式；空 = 全局默认
			ReasoningEffort string `json:"reasoningEffort"` // 会话级思考强度；空 = 配置默认
			AttachmentIDs   []uint `json:"attachmentIds"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || (req.Message == "" && len(req.AttachmentIDs) == 0) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息不能为空"})
			return
		}
		msg := req.Message
		if msg == "" {
			msg = "（图片）"
		}
		title := msg
		if r := []rune(title); len(r) > 60 {
			title = string(r[:60])
		}
		var hostID *uint
		if req.HostID > 0 {
			hostID = &req.HostID
		}
		sess, err := s.OpsAgent.CreateSessionWithAttachments(title, "manual", hostID, "user", req.Message, req.DefenseMode, req.ReasoningEffort, req.AttachmentIDs)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := s.OpsAgent.StartRunner(sess); err != nil {
			s.OpsAgent.MarkError(sess.ID, err.Error())
			c.JSON(http.StatusOK, gin.H{"ok": false, "session": sess, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "session": sess})
	})
	g.GET("/sessions", func(c *gin.Context) {
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
		offset, _ := strconv.Atoi(c.Query("offset"))
		items, total := s.OpsAgent.ListSessions(limit, offset, c.Query("q"))
		c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
	})
	g.GET("/sessions/:id", func(c *gin.Context) {
		sess, err := s.OpsAgent.GetSession(idParam(c))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		tokens, limit := s.OpsAgent.SessionContext(idParam(c))
		c.JSON(http.StatusOK, gin.H{
			"id": sess.ID, "title": sess.Title, "source": sess.Source, "status": sess.Status,
			"defenseMode": sess.DefenseMode, "reasoningEffort": sess.ReasoningEffort, "hostId": sess.HostID, "error": sess.Error,
			"createdAt": sess.CreatedAt, "updatedAt": sess.UpdatedAt, "viewedAt": sess.ViewedAt,
			"contextTokens": tokens, "contextLimit": limit, "todos": opsagent.ParseTodos(sess.Todos),
		})
	})
	// 标记已查看：前端打开会话 / 正查看的会话收到终态帧时调用，支撑「完成未查看」分组排序。
	// 回传服务端写入的 viewedAt，前端用它回写本地状态（浏览器本地时间格式与时钟不可靠）。
	g.POST("/sessions/:id/view", func(c *gin.Context) {
		t, err := s.OpsAgent.MarkSessionViewed(idParam(c))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "viewedAt": t})
	})
	g.GET("/sessions/:id/messages", func(c *gin.Context) {
		after, _ := strconv.Atoi(c.Query("afterId"))
		before, _ := strconv.Atoi(c.Query("beforeId"))
		limit, _ := strconv.Atoi(c.Query("limit"))
		c.JSON(http.StatusOK, s.OpsAgent.Messages(idParam(c), uint(after), uint(before), limit))
	})
	g.GET("/sessions/:id/todos", func(c *gin.Context) {
		items, err := s.OpsAgent.TodoItems(idParam(c))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	})
	// 当前可用工具：按会话防御模式过滤后的真实工具表（前端「工具」面板展示）
	g.GET("/tools", func(c *gin.Context) {
		sessionID, _ := strconv.ParseUint(c.Query("sessionId"), 10, 64)
		items, err := s.OpsAgent.ToolList(uint(sessionID), c.Query("mode"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	})
	g.POST("/sessions/:id/messages", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		var req struct {
			Message       string `json:"message"`
			Mode          string `json:"mode"`
			AttachmentIDs []uint `json:"attachmentIds"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || (req.Message == "" && len(req.AttachmentIDs) == 0) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息不能为空"})
			return
		}
		id := idParam(c)
		switch req.Mode {
		case "queue":
			if err := s.OpsAgent.EnqueueMessageWithAttachments(id, req.Message, req.AttachmentIDs); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "queued": true})
		case "interrupt":
			interrupted, err := s.OpsAgent.InterruptSendWithAttachments(id, req.Message, req.AttachmentIDs)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "interrupted": interrupted})
		default:
			if err := s.OpsAgent.SendMessageWithAttachments(id, req.Message, req.AttachmentIDs); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true})
		}
	})
	// ---- 排队消息（服务端持久化，刷新/切后台不丢；逐条出队发送） ----
	g.GET("/sessions/:id/queue", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"items": s.OpsAgent.ListQueue(idParam(c))})
	})
	g.POST("/sessions/:id/queue/:itemId/promote", func(c *gin.Context) {
		itemID, err := strconv.ParseUint(c.Param("itemId"), 10, 64)
		if err != nil || itemID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "排队消息 ID 非法"})
			return
		}
		interrupted, err := s.OpsAgent.PromoteQueued(idParam(c), uint(itemID))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "interrupted": interrupted})
	})
	g.DELETE("/sessions/:id/queue/:itemId", func(c *gin.Context) {
		itemID, err := strconv.ParseUint(c.Param("itemId"), 10, 64)
		if err != nil || itemID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "排队消息 ID 非法"})
			return
		}
		if err := s.OpsAgent.RemoveQueued(idParam(c), uint(itemID)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 一键全部已读（左栏菜单）：返回写入的服务端时间，前端据此回写 viewedAt（本地时钟不可靠）。
	// 路径放在 group 根而不是 /sessions/read-all：Gin 的 /sessions/:id 通配与静态段同级会冲突。
	g.POST("/read-all", func(c *gin.Context) {
		t, err := s.OpsAgent.MarkAllSessionsViewed()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "viewedAt": t})
	})
	// 回退：截断到指定消息，并导出一份「之后写了/编辑了哪些文件」的 md 清单贴在回退点下方。
	// 清单不自动还原文件：由用户复制给模型，模型按参数自行还原（见 opsagent/rewind.go 头注释）。
	g.POST("/sessions/:id/rewind", func(c *gin.Context) {
		var req struct {
			// MessageID 回退点（保留的最后一条消息）；0 = 回退到会话开头（编辑首条消息时用）。
			MessageID uint `json:"messageId"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		res, err := s.OpsAgent.RewindSession(idParam(c), req.MessageID)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})
	// 分叉：以该消息为切点把历史复制成新会话（含工具轨迹与图片附件），原会话不动。
	g.POST("/sessions/:id/fork", func(c *gin.Context) {
		var req struct {
			MessageID uint   `json:"messageId"`
			Title     string `json:"title"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.MessageID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "messageId 必填"})
			return
		}
		sess, err := s.OpsAgent.ForkSession(idParam(c), req.MessageID, req.Title)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "session": sess})
	})
	g.POST("/sessions/:id/confirm", func(c *gin.Context) {
		var req struct {
			Approve bool `json:"approve"`
		}
		_ = c.ShouldBindJSON(&req)
		if err := s.OpsAgent.Confirm(idParam(c), req.Approve); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/sessions/:id/stop", func(c *gin.Context) {
		if err := s.OpsAgent.Stop(idParam(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.PUT("/sessions/:id/effort", func(c *gin.Context) {
		var req struct {
			ReasoningEffort string `json:"reasoningEffort"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		effective, err := s.OpsAgent.SetReasoningEffort(idParam(c), req.ReasoningEffort)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "reasoningEffort": effective})
	})
	g.PUT("/sessions/:id/mode", func(c *gin.Context) {
		var req struct {
			DefenseMode string `json:"defenseMode"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		if err := s.OpsAgent.SetDefenseMode(idParam(c), req.DefenseMode); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.DELETE("/sessions/:id", func(c *gin.Context) {
		if err := s.OpsAgent.DeleteSession(idParam(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "opsagent.session.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.GET("/running-count", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"count": s.OpsAgent.RunningCount()})
	})

	// ---- 配置（模型 + 防御默认 + 事件订阅） ----
	g.GET("/config", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"llm":    s.OpsAgent.LLMView(),
			"agent":  s.OpsAgent.AgentConfig(),
			"events": opsagent.EventCatalog,
		})
	})
	g.PUT("/config", func(c *gin.Context) {
		var req struct {
			LLM struct {
				BaseURL       string `json:"baseURL"`
				APIKey        string `json:"apiKey"` // 明文；空 = 沿用旧密文
				Model         string `json:"model"`
				ContextTokens int    `json:"contextTokens"` // 模型上下文窗口，默认 300k
				// 思考强度列表（nil=未提供，保留旧列表；[]=非法，至少保留一档）
				ReasoningEfforts       []string `json:"reasoningEfforts"`
				DefaultReasoningEffort string   `json:"defaultReasoningEffort"`
			} `json:"llm"`
			Agent opsagent.AgentConfig `json:"agent"`
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
		if err != nil || json.Unmarshal(body, &req) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		var probe struct {
			Agent map[string]json.RawMessage `json:"agent"`
		}
		_ = json.Unmarshal(body, &probe)
		_, retentionSet := probe.Agent["sessionRetentionDays"]
		req.Agent.SessionRetentionSet = retentionSet
		if req.LLM.BaseURL != "" || req.LLM.Model != "" || req.LLM.APIKey != "" || req.LLM.ContextTokens > 0 ||
			req.LLM.ReasoningEfforts != nil || req.LLM.DefaultReasoningEffort != "" {
			if err := s.OpsAgent.SaveLLM(req.LLM.BaseURL, req.LLM.APIKey, req.LLM.Model, req.LLM.ContextTokens,
				req.LLM.ReasoningEfforts, req.LLM.DefaultReasoningEffort); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
		// 局部保存：前端可能只传 llm（改模型）或只传 agent（改防御配置），未提供的一侧不动
		if req.Agent.DefenseMode != "" || req.Agent.AttackMode != "" || req.Agent.EventEnabled || len(req.Agent.Events) > 0 || req.Agent.AllowSSHExec || retentionSet {
			if err := s.OpsAgent.SaveAgentConfig(req.Agent); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
		s.audit(c, "opsagent.config.save",
			"eventMode="+req.Agent.DefenseMode+" eventEnabled="+strconv.FormatBool(req.Agent.EventEnabled)+
				" sshExec="+strconv.FormatBool(req.Agent.AllowSSHExec))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/config/test", func(c *gin.Context) {
		cfg, err := s.OpsAgent.LLMDetail()
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error()})
			return
		}
		if err := s.OpsAgent.TestLLM(c.Request.Context(), cfg); err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// ---- 定时巡检 ----
	g.GET("/inspects", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"list": s.OpsAgent.InspectViews(), "catalog": opsagent.InspectCatalog})
	})
	g.POST("/inspects", func(c *gin.Context) {
		var req opsagent.InspectTask
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		isNew := req.ID == ""
		if err := s.OpsAgent.SaveInspect(req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "opsagent.inspect.save", fmt.Sprintf("%s cron=%s items=%v", req.Name, req.Cron, req.Items))
		detail := "任务已创建"
		if !isNew {
			detail = "任务已更新"
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "detail": detail})
	})
	g.DELETE("/inspects/:id", func(c *gin.Context) {
		if err := s.OpsAgent.DeleteInspect(c.Param("id")); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "opsagent.inspect.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/inspects/:id/run", func(c *gin.Context) {
		if err := s.OpsAgent.RunInspectNow(c.Param("id")); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "opsagent.inspect.run", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// ---- 记忆管理 ----
	g.GET("/memories", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.OpsAgent.ListMemories(c.Query("query"), 0))
	})
	g.DELETE("/memories/:id", func(c *gin.Context) {
		if err := s.OpsAgent.DeleteMemory(idParam(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// ---- 知识库（人工维护的操作规范，Agent 经 kb_search / kb_read 查阅） ----
	g.GET("/kb", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.OpsAgent.ListKnowledge(c.Query("query")))
	})
	g.POST("/kb", func(c *gin.Context) {
		var req model.OpsAgentKnowledge
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		isNew := req.ID == 0
		if err := s.OpsAgent.SaveKnowledge(req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "opsagent.kb.save", fmt.Sprintf("id=%d persistent=%v %s", req.ID, req.Persistent, req.Title))
		detail := "知识条目已创建"
		if !isNew {
			detail = "知识条目已更新"
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "detail": detail})
	})
	g.DELETE("/kb/:id", func(c *gin.Context) {
		if err := s.OpsAgent.DeleteKnowledge(idParam(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "opsagent.kb.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// ---- 外部 MCP（第三方 Server，仅运维 Agent 可见；不进 /mcp 对外端点） ----
	ext := s.OpsAgent.ExtMCP()
	g.GET("/extmcp", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"servers": ext.View(), "allowStdio": ext.AllowStdio()})
	})
	g.PUT("/extmcp", func(c *gin.Context) {
		var cfg extmcp.Config
		if err := c.ShouldBindJSON(&cfg); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		if err := ext.SaveConfig(cfg); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "extmcp.config.save", fmt.Sprintf("servers=%d", len(cfg.Servers)))
		c.JSON(http.StatusOK, gin.H{"ok": true, "servers": ext.View(), "allowStdio": ext.AllowStdio()})
	})
	g.POST("/extmcp/import", func(c *gin.Context) {
		var req struct {
			JSON         string `json:"json"`
			Overwrite    bool   `json:"overwrite"`
			AllowPrivate bool   `json:"allowPrivate"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.JSON) > 256*1024 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误（JSON 最大 256KB）"})
			return
		}
		res, err := ext.ImportJSON(req.JSON, extmcp.ImportOptions{Overwrite: req.Overwrite, AllowPrivate: req.AllowPrivate})
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "extmcp.import", fmt.Sprintf("added=%v updated=%v skipped=%v", res.Added, res.Updated, res.Skipped))
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res, "servers": ext.View(), "allowStdio": ext.AllowStdio()})
	})
	g.POST("/extmcp/test", func(c *gin.Context) {
		var draft extmcp.Server
		if err := c.ShouldBindJSON(&draft); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		// 测试是探测动作：给一个总超时，避免前端一直转圈
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		c.JSON(http.StatusOK, ext.Test(ctx, draft))
	})
	g.POST("/extmcp/:id/sync", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		st, err := ext.Sync(ctx, c.Param("id"))
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error(), "status": st})
			return
		}
		s.audit(c, "extmcp.sync", fmt.Sprintf("server=%s tools=%d", c.Param("id"), st.ToolCount))
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
	})
	g.DELETE("/extmcp/:id", func(c *gin.Context) {
		if err := ext.Delete(c.Param("id")); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "extmcp.config.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}
