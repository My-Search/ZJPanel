package cleanup

import (
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// AuditRetentionDays 审计日志默认保留天数。审计是安全追溯的正向证据，
// 但不能无限增长：每日清理一次，保留近 90 天足够回溯一次升级/故障窗口。
const AuditRetentionDays = 90

// NewAuditCleaner 审计日志保留期清理器（注册进全局 cleanup.Manager）。
func NewAuditCleaner(db *gorm.DB, days int) Cleaner {
	if days <= 0 {
		days = AuditRetentionDays
	}
	return auditCleaner{db: db, days: days}
}

type auditCleaner struct {
	db   *gorm.DB
	days int
}

func (auditCleaner) Name() string { return "audit.logs" }

func (c auditCleaner) Cleanup(now time.Time) (int, error) {
	cutoff := now.AddDate(0, 0, -c.days)
	removed := 0
	// 分批删除，单轮最多 2 万条，避免首次积压时一次性锁库太久。
	for removed < 20000 {
		var ids []uint
		if err := c.db.Model(&model.AuditLog{}).
			Where("time < ?", cutoff).
			Limit(1000).
			Pluck("id", &ids).Error; err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			break
		}
		res := c.db.Delete(&model.AuditLog{}, ids)
		if res.Error != nil {
			return removed, res.Error
		}
		removed += int(res.RowsAffected)
	}
	return removed, nil
}
