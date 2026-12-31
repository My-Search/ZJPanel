package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/opsagent"
)

// stashReq 「暂存 / 收回排队项」的请求体：message 是当前输入框里的内容（可以为空），
// 非空时后端会先把它存进暂存区再执行操作，避免直接覆盖用户已经敲了一半的内容。
type stashReq struct {
	Message       string              `json:"message"`
	AttachmentIDs []uint              `json:"attachmentIds"`
	References    []model.OpsAgentRef `json:"references"`
}

// registerOpsAgentRoutes AI 运维智能体：会话 CRUD / 消息与确认 / 模型与 Agent 配置 / 记忆管理。
// 会话的执行在后端 runner（页面刷新不中断）；前端经 WS 主题 opsagent 收消息与状态帧。
func (s *Server) registerOpsAgentRoutes() {
	g := s.r.Group("/api/opsagent", s.auth.Require())
	s.registerOpsRecords(g)

	// ---- 附件：图片上传即压缩，普通文件原样落盘；前端粘贴/选择后先上传，发送时只带 attachmentIds ----
	g.POST("/attachments", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(opsagent.MaxAttachmentInputBytes+1<<20))
		fh, err := c.FormFile("file")
		if err != nil {
			fail(c, http.StatusBadRequest, "opsagent.file_required", nil)
			return
		}
		src, err := fh.Open()
		if err != nil {
			fail(c, http.StatusBadRequest, "opsagent.open_upload_failed", nil)
			return
		}
		defer src.Close()
		data, err := io.ReadAll(io.LimitReader(src, int64(opsagent.MaxAttachmentInputBytes)+1))
		if err != nil {
			fail(c, http.StatusBadRequest, "opsagent.read_upload_failed", nil)
			return
		}
		if len(data) > opsagent.MaxAttachmentInputBytes {
			fail(c, http.StatusBadRequest, "opsagent.attachment_too_large",
				gin.H{"limit": opsagent.MaxAttachmentInputBytes / 1024 / 1024})
			return
		}
		sessionID, _ := strconv.ParseUint(c.PostForm("sessionId"), 10, 64)
		if sessionID > 0 {
			if _, err := s.OpsAgent.GetSession(uint(sessionID)); err != nil {
				fail(c, http.StatusBadRequest, "opsagent.session_not_found", nil)
				return
			}
		}
		a, err := s.OpsAgent.SaveAttachment(uint(sessionID), "user", fh.Filename, fh.Header.Get("Content-Type"), data)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.attachment_save_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"attachment": opsagent.AttachmentRef(a)})
	})
	g.GET("/attachments/:id", func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			fail(c, http.StatusBadRequest, "opsagent.invalid_attachment_id", nil)
			return
		}
		a, err := s.OpsAgent.GetAttachment(uint(id))
		if err != nil {
			fail(c, http.StatusNotFound, "opsagent.attachment_not_found", nil)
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
			fail(c, http.StatusBadRequest, "opsagent.host_id_required", nil)
			return
		}
		limit, _ := strconv.Atoi(c.Query("limit"))
		res, err := s.OpsAgent.ListRefDirs(uint(hostID), c.Query("path"), limit)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.list_ref_dirs_failed", err)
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
			fail(c, http.StatusBadRequest, "opsagent.message_required", nil)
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
			failErr(c, http.StatusInternalServerError, "opsagent.create_session_failed", err)
			return
		}
		if err := s.OpsAgent.StartRunner(sess); err != nil {
			s.OpsAgent.MarkError(sess.ID, err.Error())
			failErrWith(c, http.StatusOK, "opsagent.start_runner_failed", nil,
				gin.H{"ok": false, "session": sess}, err)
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
			failErr(c, http.StatusBadRequest, "opsagent.get_session_failed", err)
			return
		}
		tokens, limit := s.OpsAgent.SessionContext(idParam(c))
		c.JSON(http.StatusOK, gin.H{
			"id": sess.ID, "title": sess.Title, "source": sess.Source, "status": sess.Status,
			"defenseMode": sess.DefenseMode, "reasoningEffort": sess.ReasoningEffort, "hostId": sess.HostID, "error": sess.Error,
			"createdAt": sess.CreatedAt, "updatedAt": sess.UpdatedAt, "viewedAt": sess.ViewedAt,
			"contextTokens": tokens, "contextLimit": limit, "todos": opsagent.ParseTodos(sess.Todos),
			"activeApproval": s.OpsAgent.ActiveApproval(sess.ID),
			"latestRun":      s.OpsAgent.LatestRun(sess.ID),
		})
	})
	// 标记已查看：前端打开会话 / 正查看的会话收到终态帧时调用，支撑「完成未查看」分组排序。
	// 回传服务端写入的 viewedAt，前端用它回写本地状态（浏览器本地时间格式与时钟不可靠）。
	g.POST("/sessions/:id/view", func(c *gin.Context) {
		t, err := s.OpsAgent.MarkSessionViewed(idParam(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.mark_viewed_failed", err)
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
			failErr(c, http.StatusBadRequest, "opsagent.list_todos_failed", err)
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
			fail(c, http.StatusBadRequest, "opsagent.invalid_job_id", nil)
			return
		}
		if err := s.OpsAgent.CancelJob(idParam(c), uint(jobID)); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.cancel_job_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 当前可用工具：按会话防御模式过滤后的真实工具表（前端「工具」面板展示）
	g.GET("/tools", func(c *gin.Context) {
		sessionID, _ := strconv.ParseUint(c.Query("sessionId"), 10, 64)
		items, err := s.OpsAgent.ToolList(uint(sessionID), c.Query("mode"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.list_tools_failed", err)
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
			fail(c, http.StatusBadRequest, "opsagent.message_required", nil)
			return
		}
		id := idParam(c)
		switch req.Mode {
		case "queue":
			if err := s.OpsAgent.EnqueueMessageWithRefs(id, req.Message, req.AttachmentIDs, req.References); err != nil {
				failErr(c, http.StatusBadRequest, "opsagent.enqueue_message_failed", err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "queued": true})
		case "interrupt":
			interrupted, err := s.OpsAgent.InterruptSendWithRefs(id, req.Message, req.AttachmentIDs, req.References)
			if err != nil {
				failErr(c, http.StatusBadRequest, "opsagent.interrupt_send_failed", err)
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "interrupted": interrupted})
		default:
			if err := s.OpsAgent.SendMessageWithRefs(id, req.Message, req.AttachmentIDs, req.References); err != nil {
				if errors.Is(err, opsagent.ErrSessionRunning) {
					failErr(c, http.StatusConflict, "opsagent.session_running", err)
					return
				}
				failErr(c, http.StatusBadRequest, "opsagent.send_message_failed", err)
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
			fail(c, http.StatusBadRequest, "opsagent.invalid_queue_item_id", nil)
			return
		}
		interrupted, err := s.OpsAgent.PromoteQueued(idParam(c), uint(itemID))
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.promote_queue_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "interrupted": interrupted})
	})
	g.DELETE("/sessions/:id/queue/:itemId", func(c *gin.Context) {
		itemID, err := strconv.ParseUint(c.Param("itemId"), 10, 64)
		if err != nil || itemID == 0 {
			fail(c, http.StatusBadRequest, "opsagent.invalid_queue_item_id", nil)
			return
		}
		if err := s.OpsAgent.RemoveQueued(idParam(c), uint(itemID)); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.remove_queue_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// ---- 暂存区（服务端持久化，换电脑也能看到）：放输入框里来不及发的草稿 ----
	// 编辑排队消息 / 点回暂存时，输入框里已有的内容会由后端在同一事务里存进暂存区，
	// 因此不需要弹「将覆盖输入框内容」的确认框，两边内容都不会丢。
	g.GET("/sessions/:id/drafts", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"items": s.OpsAgent.ListDrafts(idParam(c))})
	})
	g.POST("/sessions/:id/drafts", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		var req stashReq
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		d, err := s.OpsAgent.SaveDraft(idParam(c), req.Message, req.AttachmentIDs, req.References)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.draft_save_failed", err)
			return
		}
		if d == nil {
			fail(c, http.StatusBadRequest, "opsagent.draft_empty", nil)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "draft": d})
	})
	g.DELETE("/sessions/:id/drafts/:draftId", func(c *gin.Context) {
		draftID, err := strconv.ParseUint(c.Param("draftId"), 10, 64)
		if err != nil || draftID == 0 {
			fail(c, http.StatusBadRequest, "opsagent.invalid_draft_id", nil)
			return
		}
		if err := s.OpsAgent.DeleteDraft(idParam(c), uint(draftID)); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.draft_delete_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/sessions/:id/drafts/:draftId/restore", func(c *gin.Context) {
		draftID, err := strconv.ParseUint(c.Param("draftId"), 10, 64)
		if err != nil || draftID == 0 {
			fail(c, http.StatusBadRequest, "opsagent.invalid_draft_id", nil)
			return
		}
		var req stashReq
		if c.Request.ContentLength != 0 {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
			if err := c.ShouldBindJSON(&req); err != nil {
				fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
				return
			}
		}
		draft, stashed, err := s.OpsAgent.RestoreDraft(idParam(c), uint(draftID), req.Message, req.AttachmentIDs, req.References)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.draft_restore_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "draft": draft, "stashed": stashed})
	})
	g.POST("/sessions/:id/queue/:itemId/recall", func(c *gin.Context) {
		itemID, err := strconv.ParseUint(c.Param("itemId"), 10, 64)
		if err != nil || itemID == 0 {
			fail(c, http.StatusBadRequest, "opsagent.invalid_queue_item_id", nil)
			return
		}
		var req stashReq
		if c.Request.ContentLength != 0 {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
			if err := c.ShouldBindJSON(&req); err != nil {
				fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
				return
			}
		}
		item, stashed, err := s.OpsAgent.RecallQueued(idParam(c), uint(itemID), req.Message, req.AttachmentIDs, req.References)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.recall_queue_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item, "stashed": stashed})
	})
	// 一键全部已读（左栏菜单）：返回写入的服务端时间，前端据此回写 viewedAt（本地时钟不可靠）。
	// 路径放在 group 根而不是 /sessions/read-all：Gin 的 /sessions/:id 通配与静态段同级会冲突。
	g.POST("/read-all", func(c *gin.Context) {
		t, err := s.OpsAgent.MarkAllSessionsViewed()
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.mark_all_viewed_failed", err)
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
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		res, err := s.OpsAgent.RewindSession(idParam(c), req.MessageID)
		if err != nil {
			if coded, ok := i18n.Coded(err); ok {
				fail(c, http.StatusBadRequest, coded.Code, gin.H(coded.Params))
				return
			}
			failErr(c, http.StatusBadRequest, "opsagent.rewind_failed", err)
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
			fail(c, http.StatusBadRequest, "opsagent.message_id_required", nil)
			return
		}
		sess, err := s.OpsAgent.ForkSession(idParam(c), req.MessageID, req.Title)
		if err != nil {
			if coded, ok := i18n.Coded(err); ok {
				fail(c, http.StatusBadRequest, coded.Code, gin.H(coded.Params))
				return
			}
			failErr(c, http.StatusBadRequest, "opsagent.fork_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "session": sess})
	})
	g.POST("/sessions/:id/confirm", func(c *gin.Context) {
		var req struct {
			CallID    string `json:"callId"`
			MessageID uint   `json:"messageId"`
			Approve   *bool  `json:"approve"` // false 是明确拒绝，缺失/null 则不作决定。
			Feedback  string `json:"feedback"`
		}
		sid, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		dec := json.NewDecoder(c.Request.Body)
		if err != nil || sid == 0 || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(req.CallID) == "" || req.MessageID == 0 || req.Approve == nil {
			fail(c, http.StatusBadRequest, "opsagent.approval_identity_required", nil)
			return
		}
		if req.Feedback != "" && (*req.Approve || strings.TrimSpace(req.Feedback) == "" || len([]rune(req.Feedback)) > 2000) {
			fail(c, http.StatusBadRequest, "opsagent.ops.invalid", nil)
			return
		}
		if err := s.OpsAgent.ConfirmWithFeedback(uint(sid), req.CallID, req.MessageID, *req.Approve, req.Feedback); err != nil {
			fail(c, http.StatusConflict, "opsagent.approval_inactive", nil)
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
			fail(c, http.StatusBadRequest, "opsagent.call_id_required", nil)
			return
		}
		if err := s.OpsAgent.AnswerAsk(idParam(c), req.CallID, req.Action, req.Answers); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.answer_ask_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/sessions/:id/stop", func(c *gin.Context) {
		if err := s.OpsAgent.Stop(idParam(c)); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.stop_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.PUT("/sessions/:id/effort", func(c *gin.Context) {
		var req struct {
			ReasoningEffort string `json:"reasoningEffort"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		effective, err := s.OpsAgent.SetReasoningEffort(idParam(c), req.ReasoningEffort)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.set_reasoning_effort_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "reasoningEffort": effective})
	})
	g.PUT("/sessions/:id/mode", func(c *gin.Context) {
		var req struct {
			DefenseMode string `json:"defenseMode"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if err := s.OpsAgent.SetDefenseMode(idParam(c), req.DefenseMode); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.set_defense_mode_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 下载整个会话：后端直接读全量消息导出 Markdown（不依赖前端已加载页数）。
	g.GET("/sessions/:id/export", func(c *gin.Context) {
		id := idParam(c)
		md, err := s.OpsAgent.ExportMarkdown(id)
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.export_markdown_failed", err)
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
			failErr(c, http.StatusBadRequest, "opsagent.delete_session_failed", err)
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
		loc := localeOf(c)
		events := make([]opsagent.EventDesc, len(opsagent.EventCatalog))
		copy(events, opsagent.EventCatalog)
		for i := range events {
			events[i].Group = i18n.TOr(loc, events[i].GroupKey, nil, events[i].Group)
			events[i].Desc = i18n.TOr(loc, events[i].DescKey, nil, events[i].Desc)
		}
		c.JSON(http.StatusOK, gin.H{
			"llm":    s.OpsAgent.LLMView(),
			"agent":  s.OpsAgent.AgentConfig(),
			"events": events,
		})
	})
	g.PUT("/config", func(c *gin.Context) {
		var req struct {
			LLM struct {
				// Providers 为 nil = 请求未携带提供商列表（只改思考强度）；[] = 删除全部提供商。
				Providers []opsagent.LLMProviderInput `json:"providers"`
				ActiveID  string                      `json:"activeId"`
				// API Key 为明文；空 = 沿用同 ID 旧密文。
				// 思考强度列表（nil=未提供，保留旧列表；[]=非法，至少保留一档）
				ReasoningEfforts       []string `json:"reasoningEfforts"`
				DefaultReasoningEffort string   `json:"defaultReasoningEffort"`
			} `json:"llm"`
			Agent opsagent.AgentConfig `json:"agent"`
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
		if err != nil || json.Unmarshal(body, &req) != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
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
		if req.LLM.Providers != nil || req.LLM.ActiveID != "" || req.LLM.ReasoningEfforts != nil || req.LLM.DefaultReasoningEffort != "" {
			if err := s.OpsAgent.SaveLLMProviders(req.LLM.Providers, req.LLM.ActiveID,
				req.LLM.ReasoningEfforts, req.LLM.DefaultReasoningEffort); err != nil {
				failErr(c, http.StatusBadRequest, "opsagent.save_llm_failed", err)
				return
			}
		}
		// 局部保存：前端可能只传 llm（改模型）或只传 agent（改防御配置），未提供的一侧不动
		if req.Agent.DefenseMode != "" || req.Agent.AttackMode != "" || req.Agent.EventEnabled || len(req.Agent.Events) > 0 ||
			req.Agent.AllowSSHExec || req.Agent.AllowDestructive || retentionSet || effortSet || customSet {
			if err := s.OpsAgent.SaveAgentConfig(req.Agent); err != nil {
				failErr(c, http.StatusBadRequest, "opsagent.save_agent_config_failed", err)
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
			failErrWith(c, http.StatusOK, "opsagent.load_llm_config_failed", nil, gin.H{"ok": false}, err)
			return
		}
		if err := s.OpsAgent.TestLLM(c.Request.Context(), cfg); err != nil {
			failErrWith(c, http.StatusOK, "opsagent.test_llm_failed", nil, gin.H{"ok": false}, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 切换当前使用的模型提供商（设置页列表「使用」按钮）
	g.POST("/config/llm/use", func(c *gin.Context) {
		var req struct {
			ID string `json:"id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.ID) == "" {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if err := s.OpsAgent.UseLLMProvider(req.ID); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.save_llm_failed", err)
			return
		}
		s.audit(c, "opsagent.llm.use", "provider="+strings.TrimSpace(req.ID))
		c.JSON(http.StatusOK, gin.H{"ok": true, "llm": s.OpsAgent.LLMView()})
	})
	// 模型连通性测试：传 id = 测试已保存的提供商（编辑已有提供商且密钥留空时沿用旧密文）；
	// 也可直接传 baseURL/model/apiKey 测试尚未保存的表单草稿。
	g.POST("/config/llm/test", func(c *gin.Context) {
		var req struct {
			ID      string `json:"id"`
			BaseURL string `json:"baseURL"`
			APIKey  string `json:"apiKey"` // 明文；空 = 沿用该提供商已保存的密钥
			Model   string `json:"model"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		cfg := llm.Config{BaseURL: strings.TrimSpace(req.BaseURL), APIKey: strings.TrimSpace(req.APIKey), Model: strings.TrimSpace(req.Model)}
		if id := strings.TrimSpace(req.ID); id != "" {
			stored, ok := s.OpsAgent.LLMProviderConfig(id)
			if !ok && cfg.BaseURL == "" && cfg.Model == "" {
				failErrWith(c, http.StatusOK, "opsagent.load_llm_config_failed", nil, gin.H{"ok": false}, fmt.Errorf("模型提供商不存在"))
				return
			}
			if cfg.BaseURL == "" {
				cfg.BaseURL = stored.BaseURL
			}
			if cfg.Model == "" {
				cfg.Model = stored.Model
			}
			if cfg.APIKey == "" {
				cfg.APIKey = stored.APIKey
			}
		}
		if err := cfg.Check(); err != nil {
			failErrWith(c, http.StatusOK, "opsagent.test_llm_failed", nil, gin.H{"ok": false}, err)
			return
		}
		if err := s.OpsAgent.TestLLM(c.Request.Context(), cfg); err != nil {
			failErrWith(c, http.StatusOK, "opsagent.test_llm_failed", nil, gin.H{"ok": false}, err)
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
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		isNew := req.ID == ""
		if err := s.OpsAgent.SaveInspect(req); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.save_inspect_failed", err)
			return
		}
		s.audit(c, "opsagent.inspect.save", fmt.Sprintf("%s cron=%s items=%v", req.Name, req.Cron, req.Items))
		detail := i18n.T(localeOf(c), "opsagent.inspect_created", nil)
		if !isNew {
			detail = i18n.T(localeOf(c), "opsagent.inspect_updated", nil)
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "detail": detail})
	})
	g.DELETE("/inspects/:id", func(c *gin.Context) {
		if err := s.OpsAgent.DeleteInspect(c.Param("id")); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.delete_inspect_failed", err)
			return
		}
		s.audit(c, "opsagent.inspect.delete", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/inspects/:id/run", func(c *gin.Context) {
		if err := s.OpsAgent.RunInspectNow(c.Param("id")); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.run_inspect_failed", err)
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
			failErr(c, http.StatusBadRequest, "opsagent.delete_memory_failed", err)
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
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		isNew := req.ID == 0
		if err := s.OpsAgent.SaveKnowledge(req); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.save_knowledge_failed", err)
			return
		}
		s.audit(c, "opsagent.kb.save", fmt.Sprintf("id=%d persistent=%v %s", req.ID, req.Persistent, req.Title))
		detail := i18n.T(localeOf(c), "opsagent.knowledge_created", nil)
		if !isNew {
			detail = i18n.T(localeOf(c), "opsagent.knowledge_updated", nil)
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "detail": detail})
	})
	g.DELETE("/kb/:id", func(c *gin.Context) {
		if err := s.OpsAgent.DeleteKnowledge(idParam(c)); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.delete_knowledge_failed", err)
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
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if err := ext.SaveConfig(cfg); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.save_extmcp_failed", err)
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
			fail(c, http.StatusBadRequest, "opsagent.import_json_invalid", gin.H{"max": "256KB"})
			return
		}
		res, err := ext.ImportJSON(req.JSON, extmcp.ImportOptions{Overwrite: req.Overwrite, AllowPrivate: req.AllowPrivate})
		if err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.import_extmcp_failed", err)
			return
		}
		s.audit(c, "extmcp.import", fmt.Sprintf("added=%v updated=%v skipped=%v", res.Added, res.Updated, res.Skipped))
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res, "servers": ext.View(), "allowStdio": ext.AllowStdio()})
	})
	g.POST("/extmcp/test", func(c *gin.Context) {
		var draft extmcp.Server
		if err := c.ShouldBindJSON(&draft); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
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
			failErrWith(c, http.StatusOK, "opsagent.sync_extmcp_failed", nil,
				gin.H{"ok": false, "status": st}, err)
			return
		}
		s.audit(c, "extmcp.sync", fmt.Sprintf("server=%s tools=%d", c.Param("id"), st.ToolCount))
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
	})
	g.DELETE("/extmcp/:id", func(c *gin.Context) {
		if err := ext.Delete(c.Param("id")); err != nil {
			failErr(c, http.StatusBadRequest, "opsagent.delete_extmcp_failed", err)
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
