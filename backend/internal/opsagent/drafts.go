package opsagent

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// maxDraftsPerSession 单会话暂存条数上限：暂存是输入框的「临时停车场」，
// 不是消息仓库，超过这个数量说明该清理了。
const maxDraftsPerSession = 20

// ListDrafts 会话暂存区内容（新→旧，服务端持久化，换电脑也能看到）。
func (s *Service) ListDrafts(sessionID uint) []model.OpsAgentDraft {
	items := []model.OpsAgentDraft{}
	s.db.Where("session_id = ?", sessionID).Order("id DESC").Limit(200).Find(&items)
	return items
}

func (s *Service) broadcastDrafts(sessionID uint) {
	s.broadcast(map[string]any{"type": "drafts", "sessionId": sessionID, "items": s.ListDrafts(sessionID)})
}

// buildDraft 组装一条待落库的暂存：内容为空且没有附件/引用时返回 nil（不产生空暂存）。
// 附件走 ValidateAttachments：上传时 session_id=0 的会被认领到当前会话，
// 保证孤儿附件清理不会把暂存里的图片/文件删掉。
func (s *Service) buildDraft(sessionID uint, content string, attachmentIDs []uint, references []model.OpsAgentRef) (*model.OpsAgentDraft, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachmentIDs) == 0 && len(references) == 0 {
		return nil, nil
	}
	var n int64
	s.db.Model(&model.OpsAgentDraft{}).Where("session_id = ?", sessionID).Count(&n)
	if n >= maxDraftsPerSession {
		return nil, fmt.Errorf("暂存已达上限（%d 条），请先清理", maxDraftsPerSession)
	}
	list, err := s.ValidateAttachments(sessionID, attachmentIDs)
	if err != nil {
		return nil, err
	}
	// 只做本地规范化（去重 + 路径清洗 + 标签截断），不解析资源事实：
	// 暂存只是把输入框内容原样搬过来，这里不能做 SFTP/目录读取，否则会拖住排队锁；
	// 真正发送时 ResolveReferences 还会按当时的面板状态重新解析。
	cleanRefs := normalizeRefs(references)
	return &model.OpsAgentDraft{
		SessionID:   sessionID,
		Content:     content,
		Attachments: attachmentRefs(list),
		References:  cleanRefs,
	}, nil
}

// SaveDraft 「暂存」当前输入框内容：服务端落库后清空输入框（由前端完成）。
func (s *Service) SaveDraft(sessionID uint, content string, attachmentIDs []uint, references []model.OpsAgentRef) (*model.OpsAgentDraft, error) {
	if _, err := s.GetSession(sessionID); err != nil {
		return nil, err
	}
	d, err := s.buildDraft(sessionID, content, attachmentIDs, references)
	if err != nil || d == nil {
		return nil, err
	}
	if err := s.db.Create(d).Error; err != nil {
		return nil, err
	}
	s.broadcastDrafts(sessionID)
	return d, nil
}

// DeleteDraft 删除一条暂存（附件随会话保留，不单独删实体，避免误删仍被消息引用的文件）。
func (s *Service) DeleteDraft(sessionID, draftID uint) error {
	res := s.db.Where("id = ? AND session_id = ?", draftID, sessionID).Delete(&model.OpsAgentDraft{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("暂存不存在或已恢复")
	}
	s.broadcastDrafts(sessionID)
	return nil
}

// RestoreDraft 把暂存放回输入框：同一事务里删掉这条暂存，并把输入框里已有的内容
// 存入暂存区（stash 非空时），所以「点回输入框」不会覆盖丢东西，也不需要弹确认框。
// 返回恢复出来的暂存项与本次生成的暂存项（没有内容可暂存时为 nil）。
func (s *Service) RestoreDraft(sessionID, draftID uint, stashContent string, stashAttachmentIDs []uint, stashRefs []model.OpsAgentRef) (*model.OpsAgentDraft, *model.OpsAgentDraft, error) {
	if _, err := s.GetSession(sessionID); err != nil {
		return nil, nil, err
	}
	var draft model.OpsAgentDraft
	if err := s.db.Where("id = ? AND session_id = ?", draftID, sessionID).First(&draft).Error; err != nil {
		return nil, nil, fmt.Errorf("暂存不存在或已恢复")
	}
	stash, err := s.buildDraft(sessionID, stashContent, stashAttachmentIDs, stashRefs)
	if err != nil {
		return nil, nil, err
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if stash != nil {
			if err := tx.Create(stash).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&model.OpsAgentDraft{}, draft.ID).Error
	}); err != nil {
		return nil, nil, err
	}
	s.broadcastDrafts(sessionID)
	return &draft, stash, nil
}

// RecallQueued 把排队消息收回输入框（编辑）：同一事务里把它从队列删掉，
// 并把输入框里已有的内容存入暂存区（stash 非空时），避免覆盖输入框里的草稿。
// 返回被收回的排队项；stashed 为本次生成的暂存项（可能为 nil）。
//
// 持 queueMu：runner 出队与这里删除必须互斥，否则可能「刚收回又被发出去」。
func (s *Service) RecallQueued(sessionID, itemID uint, stashContent string, stashAttachmentIDs []uint, stashRefs []model.OpsAgentRef) (*model.OpsAgentQueueItem, *model.OpsAgentDraft, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	var item model.OpsAgentQueueItem
	if err := s.db.Where("id = ? AND session_id = ?", itemID, sessionID).First(&item).Error; err != nil {
		return nil, nil, fmt.Errorf("排队消息不存在或已发送")
	}
	stash, err := s.buildDraft(sessionID, stashContent, stashAttachmentIDs, stashRefs)
	if err != nil {
		return nil, nil, err
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if stash != nil {
			if err := tx.Create(stash).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&model.OpsAgentQueueItem{}, item.ID).Error
	}); err != nil {
		return nil, nil, err
	}
	s.broadcastQueue(sessionID)
	if stash != nil {
		s.broadcastDrafts(sessionID)
	}
	return &item, stash, nil
}
