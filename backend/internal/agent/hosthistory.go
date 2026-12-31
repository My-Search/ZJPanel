package agent

import (
	"context"
	"log/slog"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/model"
)

const (
	// hostSampleInterval 与 Agent 心跳同频（15s）：一行一条采样，
	// 15 分钟窗口即 60 个点，曲线足够平滑。
	hostSampleInterval = 15 * time.Second
	// hostSampleRetention 保留 24 小时：默认只画最近 15 分钟，留出回溯余量，
	// 单个 Agent 主机一天约 5760 行，SQLite 无压力。
	hostSampleRetention = 24 * time.Hour
)

// HostMetricPoint 「走势监控」的一行：累计字节在出口按相邻采样差分成功率。
type HostMetricPoint struct {
	Time       time.Time `json:"time"`
	CPU        float64   `json:"cpu"`
	MemUsed    uint64    `json:"memUsed"`
	MemTotal   uint64    `json:"memTotal"`
	DiskUsed   uint64    `json:"diskUsed"`
	DiskTotal  uint64    `json:"diskTotal"`
	Load1      float64   `json:"load1"`
	Conns      int       `json:"conns"`
	NetIn      uint64    `json:"netIn"`
	NetOut     uint64    `json:"netOut"`
	NetRateIn  float64   `json:"netRateIn"`
	NetRateOut float64   `json:"netRateOut"`
}

// recordMetricsSample 把心跳指标落一行历史。采样从「收到心跳」这一刻起算，
// 所以面板重启不会中断（重启期间断档，曲线自然留空）。
func (s *Service) recordMetricsSample(hostID uint, m *Metrics) {
	if hostID == 0 || m == nil {
		return
	}
	s.sampleMu.Lock()
	if at, ok := s.sampleAt[hostID]; ok && time.Since(at) < hostSampleInterval {
		s.sampleMu.Unlock()
		return
	}
	s.sampleAt[hostID] = time.Now()
	prune := s.pruneAt.IsZero() || time.Since(s.pruneAt) >= time.Hour
	if prune {
		s.pruneAt = time.Now()
	}
	s.sampleMu.Unlock()

	row := &model.HostMetricSample{
		HostID: hostID, Time: m.T,
		CPU: m.CPU, MemUsed: m.MemTotal - m.MemAvailable, MemTotal: m.MemTotal,
		DiskUsed: m.DiskUsed, DiskTotal: m.DiskTotal,
		Load1: m.Load1, Conns: m.Conns, NetIn: m.NetIn, NetOut: m.NetOut,
	}
	if err := s.db.Create(row).Error; err != nil {
		// 单行写入失败不影响面板其它功能，下一轮心跳继续尝试。
		return
	}
	if prune {
		// 不让离线积压的清理任务占用控制连接的心跳读循环。
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := s.pruneMetrics(ctx, time.Now().Add(-hostSampleRetention)); err != nil {
				slog.Warn("主机历史指标清理未完成，下轮继续", "err", err)
			}
		}()
	}
}

// 每批单独提交，给其他 SQLite 写入让出机会。子查询按时间索引取 ID，
// 不依赖 SQLite 可选的 DELETE LIMIT 扩展。
func (s *Service) pruneMetrics(ctx context.Context, cut time.Time) error {
	const batch = 500
	db := s.db.WithContext(ctx)
	for {
		result := deleteExpiredSamples(db, cut, batch)
		if result.Error != nil || result.RowsAffected < batch {
			return result.Error
		}
	}
}

func deleteExpiredSamples(db *gorm.DB, cut time.Time, batch int) *gorm.DB {
	ids := db.Model(&model.HostMetricSample{}).Select("id").Where("time < ?", cut).Order("time").Limit(batch)
	return db.Where("id IN (?)", ids).Delete(&model.HostMetricSample{})
}

// MetricsHistory 返回主机最近 minutes 分钟的历史采样（时间升序，带速率）。
// minutes 上限 24 小时（与保留期一致）。
func (s *Service) MetricsHistory(hostID uint, minutes int) []HostMetricPoint {
	if hostID == 0 {
		return []HostMetricPoint{}
	}
	if minutes <= 0 {
		minutes = 15
	}
	if minutes > 24*60 {
		minutes = 24 * 60
	}
	cut := time.Now().Add(-time.Duration(minutes) * time.Minute)
	var rows []model.HostMetricSample
	if err := s.db.Where("host_id = ? AND time > ?", hostID, cut).
		Order("time").Limit(6000).Find(&rows).Error; err != nil {
		return []HostMetricPoint{}
	}
	out := make([]HostMetricPoint, 0, len(rows))
	var prev *model.HostMetricSample
	for i := range rows {
		r := &rows[i]
		p := HostMetricPoint{
			Time: r.Time, CPU: r.CPU, MemUsed: r.MemUsed, MemTotal: r.MemTotal,
			DiskUsed: r.DiskUsed, DiskTotal: r.DiskTotal, Load1: r.Load1,
			Conns: r.Conns, NetIn: r.NetIn, NetOut: r.NetOut,
		}
		if prev != nil {
			dt := r.Time.Sub(prev.Time).Seconds()
			// 断档（面板重启/离线）超过 3 个采样周期时，差分得到的是平均值，不画。
			if dt > 0 && dt <= 3*hostSampleInterval.Seconds() && r.NetIn >= prev.NetIn && r.NetOut >= prev.NetOut {
				p.NetRateIn = float64(r.NetIn-prev.NetIn) / dt
				p.NetRateOut = float64(r.NetOut-prev.NetOut) / dt
			}
		}
		out = append(out, p)
		prev = r
	}
	return out
}
