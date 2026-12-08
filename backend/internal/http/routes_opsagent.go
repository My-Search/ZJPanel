package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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

	// ---- 附件：图片上传即压缩，普通文件原样落盘；前端粘贴/选择后先上传，发送时只带 attachmentIds ----
	g.POST("/attachments", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(opsagent.MaxAttachmentInputBytes+1<<20))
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
		data, err := io.ReadAll(io.LimitReader(src, int64(opsagent.MaxAttachmentInputBytes)+1))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "读取上传文件失败"})
			return
		}
		if len(data) > opsagent.MaxAttachmentInputBytes {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("附件超过 %dMB，请先压缩或裁剪", opsagent.MaxAttachmentInputBytes/1024/1024)})
			return
		}
		sessionID, _ := strconv.ParseUint(c.PostForm("sessionId"), 10, 64)
		if sessionID > 0 {
			if _, err := s.OpsAgent.GetSession(uint(sessionID)); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "会话不存在"})
				return
			}
		}
		a, err := s.OpsAgent.SaveAttachment(uint(sessionID), "user", fh.Filename, fh.Header.Get("Content-Type"), data)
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
		// 普通文件点开即下载；图片默认内联预览。filename* 按 RFC 5987 携带中文原名。
		if c.Query("download") == "1" {
			c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"attachment-%d\"; filename*=UTF-8''%s",
				id, url.PathEscape(a.Name)))
		}
		c.Header("Cache-Control", "private, max-age=3600")
		c.File(p)
	})

	// ---- 资源引用（composer @ 选择器）：应用/网站/主机搜索 + 主机目录路径补全 ----
	g.GET("/refs/search", func(c *gin.Context) {
		limit, _ := strconv.Atoi(c.Query("limit"))
		c.JSON(http.StatusOK, s.OpsAgent.SearchRefs(c.Query("q"), limit))
	})
	g.GET("/refs/dirs", func(c *gin.Context) {
		hostID, _ := strconv.ParseUint(c.Query("hostId"), 10, 64)
		if hostID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "hostId 必填"})
			return
		}
		limit, _ := strconv.Atoi(c.Query("limit"))
		res, err := s.OpsAgent.ListRefDirs(uint(hostID), c.Query("path"), limit)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	// ---- 会话 ----
	g.POST("/sessions", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		var req struct {
			Message         string              `json:"message"`
			HostID          uint                `json:"hostId"`
			DefenseMode     string              `json:"defenseMode"`     // 会话级防御模式；空 = 全局默认
			ReasoningEffort string              `json:"reasoningEffort"` // 会话级思考强度；空 = 事件与防御里的「自定义会话思考强度」→ 模型配置默认
			AttachmentIDs   []uint              `json:"attachmentIds"`
			References      []model.OpsAgentRef `json:"references"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || (req.Message == "" && len(req.AttachmentIDs) == 0) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息不能为空"})
			return
		}
		// 未显式选档时取「自定义会话思考强度」配置（空 = 跟随模型配置默认），
		// 这样在事件与防御里配一次，就能对所有手动会话生效，而不必每次开会话都点。
		if strings.TrimSpace(req.ReasoningEffort) == "" {
			req.ReasoningEffort = s.OpsAgent.ManualSessionEffort()
		}
		msg := req.Message
		if msg == "" {
			msg = "（附件）"
		}
		title := msg
		if r := []rune(title); len(r) > 60 {
			title = string(r[:60])
		}
		var hostID *uint
		if req.HostID > 0 {
			hostID = &req.HostID
		}
		sess, err := s.OpsAgent.CreateSessionWithRefs(title, "manual", hostID, "user", req.Message, req.DefenseMode, req.ReasoningEffort, req.AttachmentIDs, req.References)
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
	// 后台命令：工作台输入框上方的「后台命令」状态条与终止按钮。
	g.GET("/sessions/:id/jobs", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"items": s.OpsAgent.ListJobs(idParam(c))})
	})
	g.POST("/sessions/:id/jobs/:jobId/cancel", func(c *gin.Context) {
		jobID, err := strconv.ParseUint(c.Param("jobId"), 10, 64)
		if err != nil || jobID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "命令任务 ID 非法"})
			return
		}
		if err := s.OpsAgent.CancelJob(idParam(c), uint(jobID)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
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
			Message       string              `json:"message"`
			Mode          string              `json:"mode"`
			AttachmentIDs []uint              `json:"attachmentIds"`
			References    []model.OpsAgentRef `json:"references"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || (req.Message == "" && len(req.AttachmentIDs) == 0) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "消息不能为空"})
			return
		}
		id := idParam(c)
		switch req.Mode {
		case "queue":
			if err := s.OpsAgent.EnqueueMessageWithRefs(id, req.Message, req.AttachmentIDs, req.References); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "queued": true})
		case "interrupt":
			interrupted, err := s.OpsAgent.InterruptSendWithRefs(id, req.Message, req.AttachmentIDs, req.References)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "interrupted": interrupted})
		default:
			if err := s.OpsAgent.SendMessageWithRefs(id, req.Message, req.AttachmentIDs, req.References); err != nil {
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
	// 分叉：以该消息为切点把历史复制成新会话（含工具轨迹与附件实体），原会话不动。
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
	// ask_user 的回答：callId 必须匹配当前挂起问题，迟到/重复回答返回错误。
	g.POST("/sessions/:id/ask", func(c *gin.Context) {
		var req struct {
			CallID  string            `json:"callId"`
			Action  string            `json:"action"` // accept | decline
			Answers map[string]string `json:"answers"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.CallID) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "callId 必填"})
			return
		}
		if err := s.OpsAgent.AnswerAsk(idParam(c), req.CallID, req.Action, req.Answers); err != nil {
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
	// 下载整个会话：后端直接读全量消息导出 Markdown（不依赖前端已加载页数）。
	g.GET("/sessions/:id/export", func(c *gin.Context) {
		id := idParam(c)
		md, err := s.OpsAgent.ExportMarkdown(id)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		title := fmt.Sprintf("opsagent-%d", id)
		if sess, serr := s.OpsAgent.GetSession(id); serr == nil && strings.TrimSpace(sess.Title) != "" {
			title = sess.Title
		}
		name := sanitizeExportName(title) + ".md"
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"opsagent-session-%d.md\"; filename*=UTF-8''%s",
			id, url.PathEscape(name)))
		c.Data(http.StatusOK, "text/markdown; charset=utf-8", []byte(md))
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
		// reasoningEffort 允许显式清空（回到跟随模型默认），因此同样按「是否携带字段」判断局部保存
		_, effortSet := probe.Agent["reasoningEffort"]
		req.Agent.ReasoningEffortSet = effortSet
		_, customSet := probe.Agent["customEffort"]
		req.Agent.CustomEffortSet = customSet
		if req.LLM.BaseURL != "" || req.LLM.Model != "" || req.LLM.APIKey != "" || req.LLM.ContextTokens > 0 ||
			req.LLM.ReasoningEfforts != nil || req.LLM.DefaultReasoningEffort != "" {
			if err := s.OpsAgent.SaveLLM(req.LLM.BaseURL, req.LLM.APIKey, req.LLM.Model, req.LLM.ContextTokens,
				req.LLM.ReasoningEfforts, req.LLM.DefaultReasoningEffort); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
		// 局部保存：前端可能只传 llm（改模型）或只传 agent（改防御配置），未提供的一侧不动
		if req.Agent.DefenseMode != "" || req.Agent.AttackMode != "" || req.Agent.EventEnabled || len(req.Agent.Events) > 0 ||
			req.Agent.AllowSSHExec || req.Agent.AllowDestructive || retentionSet || effortSet || customSet {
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

// sanitizeExportName 会话标题转安全文件名：去掉路径/保留字符与控制符，限制长度。
func sanitizeExportName(title string) string {
	var b strings.Builder
	for _, r := range title {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\n', '\r', '\t':
			b.WriteRune('-')
		default:
			if r < 0x20 {
				b.WriteRune('-')
			} else {
				b.WriteRune(r)
			}
		}
	}
	name := strings.TrimSpace(strings.Trim(b.String(), ". -"))
	if name == "" {
		name = "opsagent-session"
	}
	if rs := []rune(name); len(rs) > 60 {
		name = string(rs[:60])
	}
	return name
}
