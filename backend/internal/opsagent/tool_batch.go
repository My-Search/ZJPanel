package opsagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"gorm.io/gorm"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// registeredCall 只在当前 runner 内携带原始参数；库中保留的脱敏展示参数不能用于重新分派。
type registeredCall struct {
	llm.ToolCall
	RowID, BatchID, SessionID uint
}

func metaPhaseJSON(id, phase string, pending bool) string {
	b, _ := json.Marshal(struct {
		CallID  string `json:"callId"`
		Phase   string `json:"phase"`
		Pending bool   `json:"pending,omitempty"`
	}{id, phase, pending})
	return string(b)
}

// registerToolBatch 把声明与按声明顺序排列的工具行一次提交。回滚时不发布任何行，也不返回可执行的调用。
func (s *Service) registerToolBatch(sessionID, assistantID uint, content, reasoning string, calls []llm.ToolCall) ([]registeredCall, error) {
	if len(calls) == 0 {
		return nil, errors.New("工具批次为空")
	}
	seen := make(map[string]bool, len(calls))
	for _, c := range calls {
		if strings.TrimSpace(c.ID) == "" || seen[c.ID] || strings.TrimSpace(c.Name) == "" {
			return nil, errors.New("工具声明缺少名称或调用 ID 不唯一")
		}
		seen[c.ID] = true
	}
	assistant := model.OpsAgentMessage{SessionID: sessionID, ID: assistantID, Role: "assistant", Content: content, Reasoning: reasoning, Meta: metaToolCallsJSON(calls)}
	rows := make([]model.OpsAgentMessage, len(calls))
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if assistantID == 0 {
			if err := tx.Create(&assistant).Error; err != nil {
				return err
			}
		} else {
			r := tx.Model(&model.OpsAgentMessage{}).Where("session_id = ? AND id = ? AND role = ? AND meta = ?", sessionID, assistantID, "assistant", metaStreamingJSON()).Select("content", "reasoning", "meta").Updates(&assistant)
			if err := updatedOne(r); err != nil {
				return err
			}
			if err := tx.First(&assistant, assistantID).Error; err != nil {
				return err
			}
		}
		for i, c := range calls {
			rows[i] = model.OpsAgentMessage{SessionID: sessionID, Role: "tool", ToolBatchID: assistant.ID, ToolName: trunc(c.Name, 128), ToolArgs: trunc(sanitizeToolArgs(c.Arguments), 2000), Meta: metaPhaseJSON(c.ID, "declared", false)}
		}
		return tx.Create(&rows).Error
	})
	if err != nil {
		return nil, err
	}
	s.broadcastMessage(&assistant)
	out := make([]registeredCall, len(rows))
	for i := range rows {
		s.broadcastMessage(&rows[i])
		out[i] = registeredCall{calls[i], rows[i].ID, assistant.ID, sessionID}
	}
	return out, nil
}

func updatedOne(r *gorm.DB) error {
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected != 1 {
		return errors.New("工具记录已失效或阶段不匹配")
	}
	return nil
}
func (c registeredCall) query(db *gorm.DB) *gorm.DB {
	return db.Model(&model.OpsAgentMessage{}).Where("session_id = ? AND tool_batch_id = ? AND id = ? AND role = ?", c.SessionID, c.BatchID, c.RowID, "tool")
}
func (s *Service) broadcastCall(c registeredCall) {
	var row model.OpsAgentMessage
	if err := s.db.First(&row, c.RowID).Error; err == nil {
		s.broadcastMessage(&row)
	}
}

// dispatchCall 是一次性领取：阶段写入失败或同一调用被重复领取时，调用方必须停止，不能进入 handler。
func (s *Service) dispatchCall(c registeredCall) error {
	r := c.query(s.db).Where("meta IN ?", []string{metaPhaseJSON(c.ID, "declared", false), metaPhaseJSON(c.ID, "approval", true)}).Updates(map[string]any{"content": "", "meta": metaPhaseJSON(c.ID, "dispatching", true)})
	if err := updatedOne(r); err != nil {
		return err
	}
	s.broadcastCall(c)
	return nil
}
func (s *Service) writeCall(c registeredCall, content, meta string) error {
	if err := updatedOne(c.query(s.db).Updates(map[string]any{"content": content, "meta": meta})); err != nil {
		return err
	}
	s.broadcastCall(c)
	return nil
}
func (s *Service) writeOutcome(c registeredCall, out toolOutcome) error {
	row := model.OpsAgentMessage{Content: out.Text, Meta: metaToolJSON(c.ID), Attachments: out.Attachments}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := updatedOne(c.query(tx).Select("content", "meta", "attachments").Updates(&row)); err != nil {
			return err
		}
		if isFileMutatingTool(c.Name) && fileChangeSucceeded(out.Text) {
			return recordFileChange(tx, c.SessionID, c.RowID, c.ToolCall)
		}
		return nil
	})
	if err == nil {
		s.broadcastCall(c)
	}
	return err
}
func (s *Service) batchFailed(id uint, err error) bool {
	slog.Error("智能体工具记录失败，已停止分派", "session", id, "err", err)
	s.finish(id, "error", i18n.L("opsagent.batch_failed", nil))
	return true
}
func (s *Service) settleOnExit(sessionID, batchID uint) {
	if batchID != 0 {
		if err := s.settleToolBatch(sessionID, batchID); err != nil {
			slog.Error("工具批次收尾失败", "batch", batchID, "err", err)
		}
	}
}

func (k *streamSink) register(calls []llm.ToolCall) ([]registeredCall, error) {
	k.flush()
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.svc.registerToolBatch(k.sessionID, k.rowID, k.content.String(), k.reasoning.String(), calls)
}

func unknownToolOutcome(err error) toolOutcome {
	return toolOutcome{Unknown: true, Text: i18n.L("opsagent.tool_wait_unknown", map[string]any{"detail": fmt.Sprint(err)})}
}
