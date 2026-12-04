package opsagent

import (
	"log/slog"
	"time"

	"zjpanel/backend/internal/cleanup"
	"zjpanel/backend/internal/model"
)

// SessionCleaner 会话保留期清理器：注册进全局 cleanup.Manager（见 boot/run.go），每日检查到期会话并删除。
// 保留天数每次执行时读 AgentConfig（改设置即时生效），0=永久；活跃会话（running/waiting_confirm）不清理。
func (s *Service) SessionCleaner() cleanup.Cleaner { return sessionCleaner{s} }

type sessionCleaner struct{ s *Service }

func (sessionCleaner) Name() string { return "opsagent.sessions" }

func (c sessionCleaner) Cleanup(now time.Time) (int, error) {
	deadline := time.Now().Add(30 * time.Second)
	// 先清理选好图但一直没发送的孤儿附件（session_id=0 超过 24h），不受会话保留期影响。
	orphans := 0
	for {
		n := c.s.CleanupOrphanAttachments(now)
		orphans += n
		if n < 500 || time.Now().After(deadline) {
			break
		}
	}
	if orphans > 0 {
		slog.Info("清理未发送的智能体附件", "count", orphans)
	}
	days := c.s.AgentConfig().SessionRetentionDays
	if days <= 0 {
		return 0, nil
	}
	cutoff := now.AddDate(0, 0, -days)
	// 分批消化积压，直到清空或达到单轮时间预算，避免一次性巨删拖慢共享 cron。
	removed := 0
	for {
		var ids []uint
		if err := c.s.db.Model(&model.OpsAgentSession{}).
			Where("updated_at < ? AND status NOT IN ?", cutoff, []string{"running", "waiting_confirm"}).
			Limit(500).
			Pluck("id", &ids).Error; err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			break
		}
		before := removed
		for _, id := range ids {
			// 复用 DeleteSession：运行中的会话会被拒绝（摘取与删除之间恰好恢复运行时跳过），并级联删消息
			if err := c.s.DeleteSession(id); err != nil {
				slog.Warn("清理到期会话失败", "sessionId", id, "err", err)
				continue
			}
			removed++
		}
		if removed == before {
			break // 本轮一条都没删掉（可能全部在运行），不再空转
		}
		if time.Now().After(deadline) {
			break
		}
	}
	return removed, nil
}
