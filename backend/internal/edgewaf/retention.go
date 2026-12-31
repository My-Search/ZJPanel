package edgewaf

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/cleanup"
	"zjpanel/backend/internal/logretention"
)

// PurgeLogs 删除超过保留天数的实时防护事件与分钟计数；面板进程执行，
// 即使 worker 离线或策略关闭也能按设置生效。
func (s *Store) PurgeLogs(days int, now time.Time) (int64, error) {
	if s == nil || s.db == nil || !logretention.Valid(days) {
		return 0, nil
	}
	cut := now.AddDate(0, 0, -days)
	events := s.db.Where("time < ?", cut).Delete(&Event{})
	minutes := s.db.Where("at < ?", cut.Unix()).Delete(&minute{})
	return events.RowsAffected + minutes.RowsAffected, errors.Join(events.Error, minutes.Error)
}

type logCleaner struct {
	store  *Store
	mainDB *gorm.DB
}

// LogCleaner 实时防护日志清理器：每次执行时读取设置页的日志保留天数（默认 7 天）。
func LogCleaner(store *Store, mainDB *gorm.DB) cleanup.Cleaner {
	return logCleaner{store: store, mainDB: mainDB}
}

func (logCleaner) Name() string { return "waf.edge.logs" }

func (c logCleaner) Cleanup(now time.Time) (int, error) {
	n, err := c.store.PurgeLogs(logretention.Days(c.mainDB), now)
	return int(n), err
}
