package opsagent

import (
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 历史投影只改变模型看到的顺序与配对，不改写原始记录：
// 每个声明的 callId 恰好得到一个结果；缺证据写「未知」，绝不写成「未执行」。
func metaBool(meta, key string) bool {
	var m map[string]any
	if json.Unmarshal([]byte(meta), &m) != nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func metaMap(meta string) map[string]any {
	var m map[string]any
	if json.Unmarshal([]byte(meta), &m) == nil {
		return m
	}
	return nil
}

// projectToolHistory 把物理行投影成协议合法的模型历史。
// 新批次按 ToolBatchID 归属；旧批次以「下一条 assistant」为边界，期间允许夹入 user/event。
func projectToolHistory(rows []model.OpsAgentMessage) []model.OpsAgentMessage {
	out := make([]model.OpsAgentMessage, 0, len(rows))
	for i := 0; i < len(rows); i++ {
		r := rows[i]
		if r.Role != "assistant" {
			// 没有声明者的悬空结果（窗口截断/异常残留）不能送入模型。
			if r.Role == "tool" {
				continue
			}
			out = append(out, r)
			continue
		}
		calls := metaToolCalls(r.Meta)
		if len(calls) == 0 {
			out = append(out, r)
			continue
		}
		batch, between, next := collectBatch(rows, uint(i+1), r.ID)
		out = append(out, r)
		for _, c := range calls {
			out = append(out, projectCall(c, batch))
		}
		// 旧数据可能把用户消息夹在批次中间：整批结果排齐后再放回，保证协议完整。
		out = append(out, between...)
		i = next - 1
	}
	return out
}

// collectBatch 收集一条 assistant 声明对应的工具行。
func collectBatch(rows []model.OpsAgentMessage, start, batchID uint) (batch, between []model.OpsAgentMessage, next int) {
	next = len(rows)
	for j := int(start); j < len(rows); j++ {
		r := rows[j]
		if r.Role == "assistant" || r.Role == "summary" {
			next = j
			break
		}
		switch r.Role {
		case "tool":
			// 新行有明确批次归属；旧行（ToolBatchID=0）按相邻位置归属。
			if r.ToolBatchID == 0 || r.ToolBatchID == batchID {
				batch = append(batch, r)
			}
		case "user", "event":
			between = append(between, r)
		}
	}
	return batch, between, next
}

// projectCall 为一次声明选择唯一结果：真实终态优先，缺证据按阶段给结论。
func projectCall(c llm.ToolCall, batch []model.OpsAgentMessage) model.OpsAgentMessage {
	var finals, pendings []model.OpsAgentMessage
	for _, r := range batch {
		if metaString(r.Meta, "callId") != c.ID {
			continue
		}
		if r.ToolName != "" && r.ToolName != c.Name {
			continue
		}
		// 后台回执（job/子代理仍在跑）本身就是当前轮可读的结果。
		if metaBool(r.Meta, "pending") && !metaBool(r.Meta, "pendingActive") {
			pendings = append(pendings, r)
			continue
		}
		// 旧版重启兜底曾把所有 pending 写成「未执行」，这句不可信，投影时降为未知。
		if strings.Contains(r.Content, "面板重启，该操作未执行") && metaString(r.Meta, "phase") == "" {
			pendings = append(pendings, r)
			continue
		}
		finals = append(finals, r)
	}
	row := model.OpsAgentMessage{Role: "tool", ToolName: c.Name, Meta: metaToolJSON(c.ID)}
	if len(finals) > 0 {
		chosen := finals[0]
		for _, f := range finals[1:] {
			if strings.TrimSpace(f.Content) != strings.TrimSpace(chosen.Content) {
				row.Content = i18n.L("opsagent.history_unknown", nil)
				return row
			}
		}
		row.Content = chosen.Content
		row.Attachments = chosen.Attachments
		return row
	}
	row.Content = pendingConclusion(pendings)
	return row
}

func pendingConclusion(pendings []model.OpsAgentMessage) string {
	phase := ""
	hasAsk := false
	for _, p := range pendings {
		if p.Meta != "" && metaString(p.Meta, "phase") != "" {
			phase = metaString(p.Meta, "phase")
		}
		if strings.Contains(p.Meta, `"ask"`) {
			hasAsk = true
		}
	}
	switch {
	case len(pendings) == 0:
		return i18n.L("opsagent.history_unknown", nil)
	// 阶段写入成功才可能进入处理器；停在 declared/approval 说明没有分派。
	case phase == "declared" || phase == "approval":
		return i18n.L("opsagent.history_not_dispatched", nil)
	case hasAsk:
		return i18n.L("opsagent.history_unanswered", nil)
	default:
		return i18n.L("opsagent.history_unknown", nil)
	}
}

// ===================== 恢复与结算 =====================

// recoverToolHistory 面板启动：先标记会话/任务中断，再按持久化证据结算工具行。
// 只读证据，不重新分派，也不消费历史批准。
func (s *Service) recoverToolHistory() error {
	if err := s.db.Model(&model.OpsAgentSession{}).
		Where("status IN ?", []string{"running", "waiting_confirm"}).
		Updates(map[string]any{"status": "interrupted", "error": i18n.L("opsagent.history_session_interrupted", nil)}).Error; err != nil {
		return err
	}
	// 后台命令的进程句柄随面板消失；命令是否仍在目标机运行无法确认，不能断言已终止。
	var staleJobs []model.OpsAgentJob
	if err := s.db.Where("status = ?", "running").Find(&staleJobs).Error; err != nil {
		return err
	}
	for i := range staleJobs {
		job := &staleJobs[i]
		now := time.Now()
		job.Status, job.Error, job.FinishedAt, job.NotifiedAt = "interrupted", i18n.L("opsagent.history_job_interrupted", nil), &now, &now
		if err := s.db.Model(&model.OpsAgentJob{}).Where("id = ?", job.ID).
			Updates(map[string]any{"status": job.Status, "error": job.Error, "finished_at": &now, "notified_at": &now}).Error; err != nil {
			return err
		}
	}
	// 被恢复置为中断的后台任务不会再有自己的 goroutine 回写工具行；
	// 先释放它们占用的 pendingActive，否则 settleToolBatch 会一直跳过该工具行。
	if err := s.releaseRecoveredPendingActive(); err != nil {
		return err
	}
	// 所有会话残留的未终态工具行：有独立任务/子代理的按证据结算，其余按阶段。
	var sessionIDs []uint
	if err := unsettledTools(s.db).Distinct("session_id").Pluck("session_id", &sessionIDs).Error; err != nil {
		return err
	}
	for _, sid := range sessionIDs {
		if err := s.settleToolBatch(sid, 0); err != nil {
			return err
		}
	}
	// 半截流式行清掉 streaming 标记（否则前端把最后一条回答永久当成"正在输出"）。
	return s.db.Model(&model.OpsAgentMessage{}).Where("role = ? AND meta = ?", "assistant", metaStreamingJSON()).
		Update("meta", "").Error
}

// releaseRecoveredPendingActive 只处理已经有落库任务/子代理、且已经不在运行的工具行；
// 没有关联记录的 pendingActive 仍按原有逻辑保留，避免把无法判断归属的行抢先定稿。
func (s *Service) releaseRecoveredPendingActive() error {
	var rows []model.OpsAgentMessage
	if err := s.db.Where("role = ? AND meta LIKE ?", "tool", `%"pendingActive":true%`).Find(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		r := &rows[i]
		hasBacking, active := false, false
		var job model.OpsAgentJob
		if err := s.db.Where("tool_message_id = ?", r.ID).Order("id desc").First(&job).Error; err == nil {
			hasBacking = true
			active = job.Status == "running"
		}
		if info := subagentInfoOfMeta(r.Meta); info != nil {
			var child model.OpsAgentSession
			if err := s.db.First(&child, info.SessionID).Error; err == nil {
				hasBacking = true
				if child.Status == "running" {
					active = true
				}
			}
		}
		if !hasBacking || active {
			continue
		}
		m := metaMap(r.Meta)
		if m == nil {
			continue
		}
		delete(m, "pendingActive")
		b, err := json.Marshal(m)
		if err != nil {
			continue
		}
		if err := s.db.Model(&model.OpsAgentMessage{}).
			Where("id = ? AND meta = ?", r.ID, r.Meta).
			Update("meta", string(b)).Error; err != nil {
			return err
		}
	}
	return nil
}

// unsettledTools 未终态的工具行：新行看阶段，旧行看 pending。
// 登记阶段 pending=false（整批占位不能误显示成待审批），所以不能只查 pending。
func unsettledTools(db *gorm.DB) *gorm.DB {
	return db.Model(&model.OpsAgentMessage{}).Where("role = ?", "tool").
		Where("(meta LIKE ? OR meta LIKE ? OR meta LIKE ? OR meta LIKE ?)",
			`%"phase":"declared"%`, `%"phase":"approval"%`, `%"phase":"dispatching"%`, `%"pending":true%`)
}

// settleToolBatch 结算未完成的工具行。batchID=0 结算整个会话（含旧记录）；
// 非零只结算该批次，避免优先消息启动的新 runner 撞上旧批次。
func (s *Service) settleToolBatch(sessionID, batchID uint) error {
	q := unsettledTools(s.db.Where("session_id = ?", sessionID))
	if batchID != 0 {
		q = q.Where("tool_batch_id = ?", batchID)
	}
	var rows []model.OpsAgentMessage
	if err := q.Order("id asc").Find(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		r := &rows[i]
		// 后台命令/子代理仍在跑：完成时由它们自己原位回写，恢复不能抢先定稿。
		if metaBool(r.Meta, "pendingActive") {
			continue
		}
		content, cleanupJob := s.settlementText(r)
		if content == "" {
			continue // 任务仍在运行或子代理尚未结束
		}
		// 以读取时的 meta 做乐观锁：后台任务恰好定稿时不覆盖它的真实结果。
		res := s.db.Model(&model.OpsAgentMessage{}).
			Where("id = ? AND meta = ?", r.ID, r.Meta).
			Updates(map[string]any{"content": content, "meta": settledMeta(r.Meta)})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			continue // 已被后台任务定稿，不要再删它仍然需要的任务行
		}
		// 前台任务的句柄已随进程消失；成功写回证据后再删行，避免少一条消息又丢一条任务。
		if cleanupJob != 0 {
			if err := s.db.Delete(&model.OpsAgentJob{}, cleanupJob).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// settlementText 按持久化证据给出终态文案；返回空表示应当继续等待。
// cleanupJob 非零表示前台任务记录可在行写回后删除（后台任务保留列表与通知）。
func (s *Service) settlementText(r *model.OpsAgentMessage) (string, uint) {
	// 命令任务真实归属用 tool_message_id，不能只按会话扫描 running。
	var job model.OpsAgentJob
	hasJob := s.db.Where("tool_message_id = ?", r.ID).Order("id desc").First(&job).Error == nil
	if hasJob {
		var cleanup uint
		if !job.Background {
			cleanup = job.ID
		}
		switch job.Status {
		case "running":
			return "", 0 // 前台/后台仍可能在跑，交给任务 goroutine
		case "interrupted":
			// 面板重启前按周期写回的输出仍在任务行里：中断结算时还给模型/界面，
			// 不必因为进程句柄丢失就把已跑出的输出一起丢掉。
			if job.Background {
				view := jobViewFromRecord(job, job.Output)
				return formatCommandFinalText(view, true), cleanup
			}
			return i18n.L("opsagent.history_job_interrupted", nil), cleanup
		default:
			view := jobViewFromRecord(job, job.Output)
			return formatCommandFinalText(view, job.Background), cleanup
		}
	}
	if strings.Contains(r.Meta, `"ask"`) {
		return i18n.L("opsagent.history_unanswered", nil), 0
	}
	if info := subagentInfoOfMeta(r.Meta); info != nil {
		var child model.OpsAgentSession
		if err := s.db.First(&child, info.SessionID).Error; err != nil {
			return i18n.L("opsagent.history_unknown", nil), 0
		}
		if child.Status == "running" {
			return "", 0
		}
		result := strings.TrimSpace(child.Result)
		if result == "" {
			result = i18n.L("opsagent.history_unknown", nil)
		}
		return i18n.L("opsagent.history_child_status", map[string]any{"id": child.ID, "status": child.Status, "result": result}), 0
	}
	switch metaString(r.Meta, "phase") {
	case "declared", "approval":
		return i18n.L("opsagent.history_not_dispatched", nil), 0
	}
	return i18n.L("opsagent.history_unknown", nil), 0
}

// settledMeta 去掉实时等待标记，保留 job / subagent / ask 等结构化快照供 UI 关联。
func settledMeta(meta string) string {
	m := metaMap(meta)
	if m == nil {
		return ""
	}
	delete(m, "pending")
	delete(m, "pendingActive")
	delete(m, "phase")
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// subagentInfoOfMeta 从工具行 meta 读取子代理回执（旧/new 都有 subagent 字段）。
func subagentInfoOfMeta(meta string) *subAgentInfo {
	m := metaMap(meta)
	if m == nil {
		return nil
	}
	raw, ok := m["subagent"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var info subAgentInfo
	if json.Unmarshal(b, &info) != nil || info.SessionID == 0 {
		return nil
	}
	return &info
}
