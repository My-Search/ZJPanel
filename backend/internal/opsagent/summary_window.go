package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"gorm.io/gorm"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// ToID 是已覆盖的最后一条原文，不是后来插入的摘要 ID。
type summaryCoverage struct {
	ToID       uint `json:"toId"`
	Count      uint `json:"count"`
	Continuous bool `json:"continuous,omitempty"`
	// Degraded 表示这段原文的摘要生成失败，只写了带线索的缺口占位；原文仍在库中。
	Degraded bool `json:"degraded,omitempty"`
}

type summaryAnchor struct {
	row model.OpsAgentMessage
	summaryCoverage
	// stale 表示后面还有不可信的旧摘要：即使原文未超窗，也要用原文重建一次连续摘要，
	// 否则下一次压缩会把旧实现漏掉的尾段继续跳过。
	stale bool
}

func originalRows(db *gorm.DB, id uint) *gorm.DB {
	return db.Model(&model.OpsAgentMessage{}).Where("session_id = ? AND role NOT IN ?", id, []string{"summary", noteRole})
}

// summaryAnchor 找最后一条可信摘要。新算法写入的连续摘要可独立验证；
// 旧链只能从最早一条逐级确认「生成时窗口没有截掉原文」。
func (s *Service) summaryAnchor(id uint) (summaryAnchor, error) {
	var summaries []model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = ?", id, "summary").Order("id DESC").Find(&summaries).Error; err != nil {
		return summaryAnchor{}, err
	}
	// 新算法：完整覆盖前序历史，不依赖旧链。
	for i := range summaries {
		r := &summaries[i]
		cover, ok, err := s.validCoverage(id, r)
		if err != nil {
			return summaryAnchor{}, err
		}
		if ok && cover.Continuous {
			return summaryAnchor{row: *r, summaryCoverage: cover}, nil
		}
	}
	// 旧算法：DESC → 反转为时间正序，只接受连续前缀。
	legacy := make([]model.OpsAgentMessage, 0, len(summaries))
	for i := len(summaries) - 1; i >= 0; i-- {
		legacy = append(legacy, summaries[i])
	}
	var anchor summaryAnchor
	for i := range legacy {
		r := &legacy[i]
		cover, ok, err := s.validCoverage(id, r)
		if err != nil {
			return summaryAnchor{}, err
		}
		if !ok {
			break // 此后的摘要都建立在不可信边界上
		}
		if anchor.row.ID == 0 {
			// 首次摘要生成时，旧实现把全部原文（最多 400 条）交给模型；超过即开头被截掉。
			var visible int64
			if err := originalRows(s.db, id).Where("id < ?", r.ID).Count(&visible).Error; err != nil {
				return summaryAnchor{}, err
			}
			if visible > maxCtxMessages {
				break
			}
		} else {
			if cover.ToID <= anchor.ToID {
				break // 覆盖范围没有前进
			}
			// 旧实现生成下一条摘要时，窗口从「上一条摘要行」之后开始；上一条留下的未摘要尾段
			// 既不在旧摘要里，也不会进入新摘要——这是已知断档，旧链到此为止。
			var tail int64
			if err := originalRows(s.db, id).Where("id > ? AND id < ?", anchor.ToID, anchor.row.ID).Count(&tail).Error; err != nil {
				return summaryAnchor{}, err
			}
			if tail != 0 {
				break
			}
			// 旧窗口最多容纳 399 条原文；更多原文根本没见过。
			var visible int64
			if err := originalRows(s.db, id).Where("id > ? AND id < ?", anchor.row.ID, r.ID).Count(&visible).Error; err != nil {
				return summaryAnchor{}, err
			}
			if visible > maxCtxMessages-1 {
				break
			}
		}
		anchor = summaryAnchor{row: *r, summaryCoverage: cover}
	}
	// 有比锚点更新的摘要却没能接上：需要重建。
	anchor.stale = len(legacy) > 0 && anchor.row.ID != legacy[len(legacy)-1].ID
	return anchor, nil
}

func (s *Service) validCoverage(sessionID uint, r *model.OpsAgentMessage) (summaryCoverage, bool, error) {
	var cover summaryCoverage
	if r.Content == "" || json.Unmarshal([]byte(r.Meta), &cover) != nil {
		return cover, false, nil
	}
	if cover.ToID == 0 || cover.ToID >= r.ID {
		return cover, false, nil
	}
	var n int64
	if err := originalRows(s.db, sessionID).Where("id = ?", cover.ToID).Count(&n).Error; err != nil {
		return cover, false, err
	}
	return cover, n == 1, nil
}

// windowRows 取摘要边界之后的一段原文：newest=false 从旧到新（送模型），newest=true 取最近（界面估算）。
func (s *Service) windowRows(id uint, a summaryAnchor, newest bool) ([]model.OpsAgentMessage, bool, error) {
	n := maxCtxMessages
	if a.row.ID != 0 {
		n--
	}
	q := originalRows(s.db, id).Where("id > ?", a.ToID)
	if newest {
		q = q.Order("id DESC")
	} else {
		q = q.Order("id ASC")
	}
	var raw []model.OpsAgentMessage
	if err := q.Limit(n + 1).Find(&raw).Error; err != nil {
		return nil, false, err
	}
	overflow := len(raw) > n
	if overflow {
		raw = raw[:n]
	}
	if newest {
		slices.Reverse(raw)
	}
	if a.row.ID != 0 {
		raw = append([]model.OpsAgentMessage{a.row}, raw...)
	}
	return raw, overflow, nil
}

func (s *Service) sessionRows(id uint) []model.OpsAgentMessage {
	a, err := s.summaryAnchor(id)
	if err == nil {
		var rows []model.OpsAgentMessage
		rows, _, err = s.windowRows(id, a, true)
		if err == nil {
			return rows
		}
	}
	slog.Warn("读取上下文窗口失败", "session", id, "err", err)
	return nil
}

// prepareWindow runner 专用：从旧到新读原文。若尾部窗口装不下，先把前缀压成连续摘要，
// 绝不允许跳过开头几条原文（那正是旧实现丢限制/丢结果的根因）。
func (s *Service) prepareWindow(ctx context.Context, sess *model.OpsAgentSession, cfg llm.Config) ([]model.OpsAgentMessage, error) {
	a, err := s.summaryAnchor(sess.ID)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, overflow, err := s.windowRows(sess.ID, a, false)
		if err != nil {
			return nil, err
		}
		if !overflow && !a.stale {
			return rows, nil
		}
		boundary := compactBoundary(rows, 0, s.summaryInputBudget())
		if boundary == 0 {
			// 窗口开头可能是上一批的悬空工具结果（投影时本来就会被丢弃），
			// 先去掉它们再找切点，避免因一条孤儿结果让整个会话永久无法继续。
			if len(rows) > 0 && rows[0].Role == "tool" {
				for len(rows) > 0 && rows[0].Role == "tool" {
					rows = rows[1:]
				}
				boundary = compactBoundary(rows, 0, s.summaryInputBudget())
			}
		}
		if boundary == 0 {
			if !overflow {
				return rows, nil // 剩余内容太少，直接以原文发送，绝不跳过
			}
			return nil, fmt.Errorf("无法在消息窗口内找到完整工具批次的边界")
		}
		next, err := s.compactPrefix(sess, ctx, cfg, rows, boundary)
		if err != nil {
			return nil, err
		}
		if next.ToID <= a.ToID {
			return nil, fmt.Errorf("摘要覆盖范围未推进")
		}
		a = next
	}
}

func (s *Service) historyReadFailed(id uint, ctx context.Context, err error) {
	if ctx.Err() != nil {
		s.finish(id, "interrupted", "已手动停止")
		return
	}
	slog.Error("重建模型历史失败", "session", id, "err", err)
	s.finish(id, "error", i18n.L("opsagent.history_rebuild_failed", map[string]any{"reason": err.Error()}))
}
