package opsagent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/paneltz"
)

// 会话回退 / 分叉。
//
// 回退（Rewind）：把会话截断到指定消息，并把该点之后所有 write_file / edit_file 的完整调用参数
// 导出成一份 markdown，作为 role=note 的消息贴在回退点下方。note 不进模型上下文（buildContext 忽略），
// 只用于展示与复制：用户把这段 md 复制给模型，模型据此还原文件。
//
// 为什么不要求模型填「修改原因」：edit_file 的 old_string/new_string 本身就是可逆载荷，
// write_file 的 content 也自带上下文，导出的参数足以还原；模型自述的原因容易写成空话，
// 反而挤占参数空间。所以这里只忠实记录调用参数，不做主观描述。
//
// 分叉（Fork）：把指定消息及之前的历史完整克隆到新会话（含工具轨迹、推理、附件实体），
// 新会话不启动 runner，等用户继续输入。源会话运行中也可以分叉：消息只追加，切点之前的历史是稳定快照；
// 唯一要求是切点所在集合已定稿（不能是流式助手行或仍在分派的工具行）。

const (
	// maxRewindDocChars 回退清单单次导出上限：note 行会整行推给前端渲染，
	// 多条大文件写入叠加后可能达到数 MB，截断并显式提示，避免把浏览器拖死。
	maxRewindDocChars = 120_000
	// noteRole 回退清单行的角色标记（不参与模型上下文）。
	noteRole = "note"
)

// FileChangeView 回退清单里的一条文件变更（前端也用它渲染结构化卡片）。
type FileChangeView struct {
	Tool       string    `json:"tool"` // write_file | edit_file
	Path       string    `json:"path"`
	HostID     uint      `json:"hostId"`
	Arguments  string    `json:"arguments"` // 完整原始参数 JSON
	MessageID  uint      `json:"messageId"`
	OccurredAt time.Time `json:"occurredAt"`
}

// RewindResult 回退结果：被截断的消息条数 + 导出清单 + 新插入的 note 行。
type RewindResult struct {
	Truncated int                    `json:"truncated"`
	Files     []FileChangeView       `json:"files"`
	Doc       string                 `json:"doc"`
	Note      *model.OpsAgentMessage `json:"note"`
	Session   *model.OpsAgentSession `json:"session"`
}

// recordFileChange 记录一次成功的写/编辑操作（完整参数，不做截断/脱敏）。
// 只记录真正写入成功的调用：失败的调用没有产生文件变更，回退时列出来只会误导。
func recordFileChange(tx *gorm.DB, sessionID, messageID uint, call llm.ToolCall) error {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return err
	}
	path, _ := args["path"].(string)
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("文件变更缺少路径")
	}
	rec := model.OpsAgentFileChange{
		SessionID: sessionID, ToolMessageID: messageID, Tool: call.Name,
		Path: trunc(path, 1000), HostID: uint(numOf(args["hostId"])), Arguments: call.Arguments,
	}
	return tx.Create(&rec).Error
}

// listFileChangesAfter 取回退点之后的文件变更（按执行顺序）。
// 以工具消息 id 为界而不是时间戳：同一会话内消息 id 严格递增，时间戳在同毫秒内可能并列。
func (s *Service) listFileChangesAfter(sessionID, afterMessageID uint) []model.OpsAgentFileChange {
	var rows []model.OpsAgentFileChange
	s.db.Where("session_id = ? AND tool_message_id > ?", sessionID, afterMessageID).
		Order("tool_message_id asc").Find(&rows)
	return rows
}

// RewindSession 回退会话到指定消息：删除其后的消息/排队/文件变更记录，
// 插入一条 note 行承载可复制的回退清单，会话回到 idle。
// messageID=0 表示回退到会话开头（删除全部消息），供「编辑首条用户消息」使用。
func (s *Service) RewindSession(sessionID, messageID uint) (*RewindResult, error) {
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return nil, err
	}
	// 两道检查：库里的状态可能是上一刻的快照，内存 runs 才是「现在有没有 goroutine 在写这个会话」。
	s.mu.Lock()
	live := s.runs[sessionID] != nil
	s.mu.Unlock()
	if live || sess.Status == "running" || sess.Status == "waiting_confirm" {
		return nil, fmt.Errorf("会话正在运行，请先停止再回退")
	}
	// 回退点（保留的最后一条消息）：0 = 会话开头，不保留任何消息。
	var target *model.OpsAgentMessage
	if messageID > 0 {
		var t model.OpsAgentMessage
		if err := s.db.Where("id = ? AND session_id = ?", messageID, sessionID).First(&t).Error; err != nil {
			return nil, fmt.Errorf("回退目标消息不存在")
		}
		if t.Role == noteRole {
			return nil, fmt.Errorf("不能回退到回退清单本身")
		}
		if err := s.validateCutPoint(sessionID, &t); err != nil {
			return nil, err
		}
		target = &t
	}

	changes := s.listFileChangesAfter(sessionID, messageID)
	doc := buildRewindDoc(sess, target, changes)

	// 先算被截断的条数（删完就查不到了），再在一个事务里清理 + 插入清单行。
	var truncated int64
	s.db.Model(&model.OpsAgentMessage{}).
		Where("session_id = ? AND id > ? AND role <> ?", sessionID, messageID, noteRole).
		Count(&truncated)

	tx := s.db.Begin()
	if tx.Error != nil {
		return nil, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()
	// 回退点之后的回退清单行本身也要清掉：它们描述的是即将被删除的历史。
	if err := tx.Where("session_id = ? AND id > ?", sessionID, messageID).
		Delete(&model.OpsAgentMessage{}).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Where("session_id = ? AND tool_message_id > ?", sessionID, messageID).
		Delete(&model.OpsAgentFileChange{}).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	// 排队消息是「回退点之后的任务」：保留会让会话一回退就自动继续跑已放弃的计划。
	if err := tx.Where("session_id = ?", sessionID).Delete(&model.OpsAgentQueueItem{}).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	// 回退时不会运行中（上面已检查）；后台命令任务记录属于被截断的工作，一并清掉。
	if err := tx.Where("session_id = ?", sessionID).Delete(&model.OpsAgentJob{}).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	// 旧清单行全部清掉：清单只保留最新一份（多次回退叠加会在时间线上堆出互相矛盾的旧清单）。
	if err := tx.Where("session_id = ? AND role = ?", sessionID, noteRole).
		Delete(&model.OpsAgentMessage{}).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	note := model.OpsAgentMessage{
		SessionID: sessionID, Role: noteRole, Content: doc,
		Meta: fmt.Sprintf(`{"rewind":true,"targetId":%d,"files":%d}`, messageID, len(changes)),
	}
	if err := tx.Create(&note).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	// 会话状态回 idle，清错误与任务清单（清单属于被放弃的那段工作）；
	// viewed_at/updated_at 用同一时间戳推进：回退是用户主动操作，不该落进「完成未查看」分组
	// （两者若由 GORM 分别取时间，viewed_at < updated_at 会让会话一直判为未读）。
	now := time.Now()
	if err := tx.Model(&model.OpsAgentSession{}).Where("id = ?", sessionID).
		Updates(map[string]any{"status": "idle", "error": "", "todos": "", "viewed_at": now, "updated_at": now}).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit().Error; err != nil {
		return nil, err
	}
	// 清理被截断消息独占的附件实体（原图/缩略图文件 + 记录），避免磁盘泄漏。
	s.pruneUnreferencedAttachments(sessionID)

	views := make([]FileChangeView, 0, len(changes))
	for _, c := range changes {
		views = append(views, FileChangeView{
			Tool: c.Tool, Path: c.Path, HostID: c.HostID, Arguments: c.Arguments,
			MessageID: c.ToolMessageID, OccurredAt: c.CreatedAt,
		})
	}
	s.audit("opsagent.session.rewind", fmt.Sprintf("session=%d target=%d truncated=%d files=%d", sessionID, messageID, truncated, len(changes)))

	// 广播：先让所有客户端本地截断（type=rewind），再推清单行与状态。
	s.broadcast(map[string]any{"type": "rewind", "sessionId": sessionID, "messageId": messageID})
	s.broadcastMessage(&note)
	s.broadcast(map[string]any{"type": "status", "sessionId": sessionID, "status": "idle", "error": ""})
	s.broadcast(map[string]any{"type": "todo", "sessionId": sessionID, "todos": []TodoItem{}})

	// 返回给调用方的会话快照要反映回退后的真实状态，而不是回退前读到的旧值。
	sess.Status, sess.Error, sess.Todos = "idle", "", ""
	sess.ViewedAt, sess.UpdatedAt = &now, now

	return &RewindResult{
		Truncated: int(truncated), Files: views, Doc: doc, Note: &note, Session: sess,
	}, nil
}

// validateCutPoint 校验切点可用于截断/分叉：切点之后的内容会被丢弃，切点本身保留。
// 带 tool_calls 的 assistant 行不能作为切点——它的工具结果行在切点之后，会被一并删掉；
// 工具行只有在整批结果都已保留（即它是最后一个结果）时才能切，否则同样留下半批。
// 半批在模型投影里虽能补「未知」，但用户会丢失本可保留的结果，没有理由允许。
func (s *Service) validateCutPoint(sessionID uint, row *model.OpsAgentMessage) error {
	if row.Role == "assistant" && len(metaToolCalls(row.Meta)) > 0 {
		return i18n.E("opsagent.partial_batch_cut", nil)
	}
	if row.Role != "tool" {
		return nil
	}
	var assistant model.OpsAgentMessage
	if row.ToolBatchID != 0 {
		if err := s.db.First(&assistant, row.ToolBatchID).Error; err != nil || assistant.Role != "assistant" {
			return nil
		}
	} else if err := s.db.Where("session_id = ? AND role = ? AND id < ?", sessionID, "assistant", row.ID).
		Order("id desc").First(&assistant).Error; err != nil {
		return nil
	}
	calls := metaToolCalls(assistant.Meta)
	if len(calls) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(calls))
	for _, c := range calls {
		wanted[c.ID] = true
	}
	var later []model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND id > ?", sessionID, row.ID).Order("id asc").Find(&later).Error; err != nil {
		return err
	}
	for i := range later {
		r := &later[i]
		if r.Role == "assistant" || r.Role == "summary" {
			break // 下一条声明开始新批次
		}
		if r.Role != "tool" || (r.ToolBatchID != 0 && r.ToolBatchID != assistant.ID) {
			continue
		}
		if wanted[metaString(r.Meta, "callId")] {
			return i18n.E("opsagent.partial_batch_cut", nil)
		}
	}
	return nil
}

// buildRewindDoc 生成可复制的回退清单 markdown。target=nil 表示回退到会话开头（无保留消息）。
func buildRewindDoc(sess *model.OpsAgentSession, target *model.OpsAgentMessage, changes []model.OpsAgentFileChange) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 会话回退清单\n\n")
	fmt.Fprintf(&b, "- 会话：%s（#%d）\n", sess.Title, sess.ID)
	if target == nil {
		b.WriteString("- 回退点：会话开头（此前的消息全部移除）\n")
	} else {
		fmt.Fprintf(&b, "- 回退点：消息 #%d（%s）\n", target.ID, target.CreatedAt.In(paneltz.Current()).Format("2006-01-02 15:04:05"))
	}
	fmt.Fprintf(&b, "- 回退时间：%s\n\n", paneltz.Now().Format("2006-01-02 15:04:05"))
	if len(changes) == 0 {
		b.WriteString("该回退点之后没有文件写入/编辑操作，无需还原文件。\n")
		return b.String()
	}
	b.WriteString(fmt.Sprintf("该回退点之后共有 %d 次文件写入/编辑，按执行顺序排列。\n", len(changes)))
	b.WriteString("还原方式：`edit_file` 把 old_string 与 new_string 互换后再执行一次；")
	b.WriteString("`write_file` 用改动前的内容整体重写（append=true 的追加需先删除追加部分）。")
	b.WriteString("从最后一条开始倒序还原，可避免同文件多次修改互相干扰。\n\n")

	truncated := false
	for i, c := range changes {
		if b.Len() > maxRewindDocChars {
			truncated = true
			break
		}
		fmt.Fprintf(&b, "## %d. %s · `%s`\n\n", i+1, c.Tool, c.Path)
		host := "面板本机"
		if c.HostID > 0 {
			host = fmt.Sprintf("主机 #%d", c.HostID)
		}
		fmt.Fprintf(&b, "- 位置：%s\n- 时间：%s\n\n", host, c.CreatedAt.In(paneltz.Current()).Format("2006-01-02 15:04:05"))
		b.WriteString("```json\n")
		b.WriteString(prettyJSONOrRaw(c.Arguments))
		b.WriteString("\n```\n\n")
	}
	if truncated {
		b.WriteString(fmt.Sprintf("\n> 清单过长已截断（上限 %d 字符），剩余条目请到会话消息的工具卡片中查看。\n", maxRewindDocChars))
	}
	return b.String()
}

// prettyJSONOrRaw 参数美化输出；非法 JSON 原样返回（工具参数理论上是合法 JSON，兜底而已）。
func prettyJSONOrRaw(raw string) string {
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return raw
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return raw
	}
	return string(out)
}

// pruneUnreferencedAttachments 删除会话里不再被任何消息/排队项引用的附件（记录 + 磁盘文件）。
// 只处理本会话的附件：分叉会话的附件实体是独立复制的，互不影响。
func (s *Service) pruneUnreferencedAttachments(sessionID uint) {
	var msgs []model.OpsAgentMessage
	s.db.Where("session_id = ?", sessionID).Select("id", "attachments").Find(&msgs)
	var queue []model.OpsAgentQueueItem
	s.db.Where("session_id = ?", sessionID).Select("id", "attachments").Find(&queue)
	used := map[uint]bool{}
	for i := range msgs {
		for _, a := range msgs[i].Attachments {
			used[a.ID] = true
		}
	}
	for i := range queue {
		for _, a := range queue[i].Attachments {
			used[a.ID] = true
		}
	}
	var list []model.OpsAgentAttachment
	s.db.Where("session_id = ?", sessionID).Find(&list)
	for i := range list {
		a := &list[i]
		if used[a.ID] {
			continue
		}
		if a.Path != "" {
			_ = os.Remove(a.Path)
		}
		if a.ThumbPath != "" {
			_ = os.Remove(a.ThumbPath)
		}
		s.db.Delete(&model.OpsAgentAttachment{}, a.ID)
	}
}

// ForkSession 以指定消息为切点把历史克隆成新会话（原会话不动），返回新会话。
// 附件实体一并复制：附件文件按会话分目录存放，共享 ID 会在原会话删除时被连带清理。
//
// 运行中允许分叉：消息只追加，切点之前的行不会被 runner 再改写，复制出来是稳定快照。
// 但切点集合必须已定稿——流式助手行（meta streaming）会在新会话里永远显示为「输出中」，
// 停在 declared/approval/dispatching 的工具行会永远显示为「等待中」，都拒绝复制。
func (s *Service) ForkSession(sessionID, messageID uint, title string) (*model.OpsAgentSession, error) {
	src, err := s.GetSession(sessionID)
	if err != nil {
		return nil, err
	}
	var target model.OpsAgentMessage
	if err := s.db.Where("id = ? AND session_id = ?", messageID, sessionID).First(&target).Error; err != nil {
		return nil, fmt.Errorf("分叉目标消息不存在")
	}
	if err := s.validateCutPoint(sessionID, &target); err != nil {
		return nil, err
	}
	// 读出复制快照并确认其中没有仍在处理的行（见 forkableSnapshot）：
	// 已定稿的行不会再被 runner 改写，复制出去就是稳定快照。
	var rows []model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND id <= ?", sessionID, messageID).Order("id asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	if err := forkableSnapshot(rows); err != nil {
		return nil, err
	}
	if title = strings.TrimSpace(title); title == "" {
		title = "分叉 · " + src.Title
	}

	dst := model.OpsAgentSession{
		Title: trunc(title, 80), Source: "fork", Status: "idle",
		DefenseMode: src.DefenseMode, ReasoningEffort: src.ReasoningEffort, HostID: src.HostID,
		// 任务清单不继承：源会话的清单反映的是最新状态（可能包含分叉点之后的工作），
		// 带到新会话会误导模型「这些已经做过」。
	}
	if err := s.db.Create(&dst).Error; err != nil {
		return nil, err
	}

	// 附件复制：先一次性建好「旧附件 ID → 新附件 ID」映射，再逐条改写消息里的引用。
	attMap := s.copyAttachmentsToSession(sessionID, dst.ID, rows)
	// 文件变更记录同样重映射（分叉后仍可对分叉会话再回退）。
	var changeRows []model.OpsAgentFileChange
	s.db.Where("session_id = ? AND tool_message_id <= ?", sessionID, messageID).
		Order("tool_message_id asc").Find(&changeRows)
	msgIDMap := make(map[uint]uint, len(rows))

	for i := range rows {
		r := rows[i]
		refs := make([]model.OpsAgentAttachmentRef, 0, len(r.Attachments))
		for _, a := range r.Attachments {
			if nid, ok := attMap[a.ID]; ok {
				a.ID = nid
			}
			refs = append(refs, a)
		}
		meta, content := forkRowMeta(&r, sessionID, msgIDMap)
		row := model.OpsAgentMessage{
			SessionID: dst.ID, Role: r.Role, Content: content, Reasoning: r.Reasoning,
			ToolName: r.ToolName, ToolArgs: r.ToolArgs, Meta: meta,
			Attachments: refs, References: r.References, ReferenceContext: r.ReferenceContext, CreatedAt: r.CreatedAt,
		}
		// 新批次归属必须指向副本里的 assistant 行，否则投影会把结果当孤儿丢掉。
		if r.ToolBatchID != 0 {
			row.ToolBatchID = msgIDMap[r.ToolBatchID]
		}
		if err := s.db.Create(&row).Error; err != nil {
			slog.Warn("分叉消息复制失败", "session", dst.ID, "err", err)
			continue
		}
		msgIDMap[r.ID] = row.ID
	}
	for _, c := range changeRows {
		nid, ok := msgIDMap[c.ToolMessageID]
		if !ok {
			continue
		}
		_ = s.db.Create(&model.OpsAgentFileChange{
			SessionID: dst.ID, ToolMessageID: nid, Tool: c.Tool,
			Path: c.Path, HostID: c.HostID, Arguments: c.Arguments, CreatedAt: c.CreatedAt,
		}).Error
	}

	s.audit("opsagent.session.fork", fmt.Sprintf("from=%d to=%d target=%d messages=%d", sessionID, dst.ID, messageID, len(rows)))
	s.broadcast(map[string]any{"type": "session", "session": dst})
	return &dst, nil
}

// forkableSnapshot 校验复制集合里没有仍在处理的行。
// 运行中分叉时，切点之前已定稿的行不会再被 runner 改写；但流式助手行与尚未出结果的
// 工具行会停在「输出中 / 等待中」，且分叉会话没有 runner 能再推进它们，必须拒绝。
// 带 pendingActive 的后台任务回执本身是可读结果，由 forkRowMeta 冻结成静态回执，允许复制。
func forkableSnapshot(rows []model.OpsAgentMessage) error {
	for i := range rows {
		r := &rows[i]
		if r.Role == "assistant" && metaBool(r.Meta, "streaming") {
			return i18n.E("opsagent.fork_in_flight", nil)
		}
		if r.Role == "tool" && !metaBool(r.Meta, "pendingActive") &&
			(metaBool(r.Meta, "pending") || metaString(r.Meta, "phase") != "") {
			return i18n.E("opsagent.fork_in_flight", nil)
		}
	}
	return nil
}

// forkRowMeta 把复制行里的会话内引用（摘要 toId、批次 ID 存于字段）重映射到新会话。
// 仍在运行的后台任务回执只保留静态快照：分叉不接管源会话的任务，也不能永远显示等待。
func forkRowMeta(r *model.OpsAgentMessage, srcSession uint, msgIDMap map[uint]uint) (string, string) {
	m := metaMap(r.Meta)
	if m == nil {
		return r.Meta, r.Content
	}
	content := r.Content
	if toID := uint(numOf(m["toId"])); toID != 0 {
		if nid, ok := msgIDMap[toID]; ok {
			m["toId"] = nid
		} else {
			delete(m, "toId") // 边界消息未复制成功：宁可让摘要失效重算，也不指向其他会话
		}
	}
	if r.Role == "tool" && metaBool(r.Meta, "pending") {
		active := metaBool(r.Meta, "pendingActive")
		conclusion := ""
		if !active {
			conclusion = pendingConclusion([]model.OpsAgentMessage{*r})
		}
		delete(m, "pending")
		delete(m, "pendingActive")
		delete(m, "phase")
		m["forkReceipt"] = true
		m["sourceSessionId"] = srcSession
		if active {
			content = i18n.L("opsagent.history_fork_receipt", map[string]any{"sessionId": srcSession}) + "\n\n" + content
		} else {
			content = conclusion
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return r.Meta, r.Content
	}
	return string(b), content
}

// copyAttachmentsToSession 把消息引用到的附件实体复制到目标会话目录，返回旧 ID → 新 ID。
// 复制失败（文件缺失等）时跳过该附件：消息里的引用保留旧 ID，前端加载失败降级为占位，
// 不影响分叉本身。
func (s *Service) copyAttachmentsToSession(fromSession, toSession uint, rows []model.OpsAgentMessage) map[uint]uint {
	out := map[uint]uint{}
	seen := map[uint]bool{}
	var ids []uint
	for i := range rows {
		for _, a := range rows[i].Attachments {
			if a.ID == 0 || seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			ids = append(ids, a.ID)
		}
	}
	if len(ids) == 0 {
		return out
	}
	var list []model.OpsAgentAttachment
	s.db.Where("id IN ?", ids).Find(&list)
	for i := range list {
		src := &list[i]
		path, thumb, err := s.copyAttachmentFiles(src, toSession)
		if err != nil {
			slog.Warn("分叉附件复制失败", "attachment", src.ID, "err", err)
			continue
		}
		rec := model.OpsAgentAttachment{
			SessionID: toSession, Kind: src.Kind, Name: src.Name, MimeType: src.MimeType,
			Size: src.Size, Width: src.Width, Height: src.Height,
			Path: path, ThumbPath: thumb, CreatedAt: src.CreatedAt,
		}
		if err := s.db.Create(&rec).Error; err != nil {
			continue
		}
		out[src.ID] = rec.ID
	}
	return out
}
