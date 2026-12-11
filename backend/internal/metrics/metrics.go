package metrics

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/procstat"
	"zjpanel/backend/internal/ws"
)

// Service 服务器指标：gopsutil 快照 + 周期采样入库（默认 60s，保留 30 天）+ WS 推送。

type Snapshot struct {
	Time       time.Time `json:"time"`
	CPU        float64   `json:"cpu"`
	MemUsed    uint64    `json:"memUsed"`
	MemTotal   uint64    `json:"memTotal"`
	MemPct     float64   `json:"memPct"`
	SwapUsed   uint64    `json:"swapUsed"`
	SwapTotal  uint64    `json:"swapTotal"`
	Load1      float64   `json:"load1"`
	Load5      float64   `json:"load5"`
	Load15     float64   `json:"load15"`
	NetIn      uint64    `json:"netIn"` // 累计
	NetOut     uint64    `json:"netOut"`
	NetRateIn  float64   `json:"netRateIn"` // B/s
	NetRateOut float64   `json:"netRateOut"`
	Disks      []Disk    `json:"disks"`
	Uptime     uint64    `json:"uptime"`
	OS         string    `json:"os"`
	Hostname   string    `json:"hostname"`
}

type Disk struct {
	Device  string  `json:"device"`
	Mount   string  `json:"mount"`
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	UsedPct float64 `json:"usedPct"`
}

type Service struct {
	db      *gorm.DB
	hub     *ws.Hub
	mu      sync.RWMutex
	last    *Snapshot
	lastAt  time.Time
	proc    *procstat.Collector
	lastNet struct {
		in, out uint64
		t       time.Time
	}
	stop chan struct{}
	once sync.Once
}

func New(db *gorm.DB, hub *ws.Hub) *Service {
	return &Service{db: db, hub: hub, stop: make(chan struct{}), proc: procstat.NewCollector()}
}

func (s *Service) Close() {
	s.once.Do(func() {
		close(s.stop)
		s.proc.Close()
	})
}

// Start 启动采样与 WS 推送循环。
// 实时快照循环（3s）：无人订阅 metrics WS 时完全跳过采集（历史采样由入库循环独立负责，
// /api/metrics/current 是按需快照），空闲时不产生 gopsutil 调用开销。
func (s *Service) Start() {
	go func() {
		// 首次 cpu percent 需要间隔
		_, _ = cpu.Percent(300*time.Millisecond, false)
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-tick.C:
				if s.hub.Count("metrics") == 0 {
					continue
				}
				snap := s.Snapshot()
				s.mu.Lock()
				prev := s.last
				s.last, s.lastAt = snap, time.Now()
				s.mu.Unlock()
				// 网络速率：间隔超过数个周期（空闲后恢复/调度停顿）时差分无意义，置零等下一帧
				if prev != nil {
					dt := snap.Time.Sub(prev.Time).Seconds()
					if dt > 0 && dt <= 15 {
						snap.NetRateIn = float64(snap.NetIn-prev.NetIn) / dt
						snap.NetRateOut = float64(snap.NetOut-prev.NetOut) / dt
					}
				}
				b, _ := json.Marshal(snap)
				s.hub.Broadcast("metrics", b)
			}
		}
	}()
	// 采样入库（60s）：历史图表的数据源，与是否有观看者无关；过期清理降频到每小时
	go func() {
		tick := time.NewTicker(60 * time.Second)
		defer tick.Stop()
		var lastPrune time.Time
		for {
			select {
			case <-s.stop:
				return
			case <-tick.C:
				snap := s.snapshotRaw()
				if snap == nil {
					continue
				}
				s.db.Create(&model.MetricSample{
					Time: snap.Time, CPU: snap.CPU,
					MemUsed: snap.MemUsed, MemTotal: snap.MemTotal,
					NetIn: snap.NetIn, NetOut: snap.NetOut, Load1: snap.Load1,
				})
				// 清理 30 天前（每小时一次即可，不必每分钟全表扫描）
				if lastPrune.IsZero() || time.Since(lastPrune) >= time.Hour {
					lastPrune = time.Now()
					cut := lastPrune.AddDate(0, 0, -30)
					s.db.Where("time < ?", cut).Delete(&model.MetricSample{})
				}
			}
		}
	}()
}

func (s *Service) snapshotRaw() *Snapshot {
	ctx := context2()
	snap := &Snapshot{Time: time.Now()}
	if pct, err := cpu.Percent(0, false); err == nil && len(pct) > 0 {
		snap.CPU = pct[0]
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		snap.MemUsed, snap.MemTotal = vm.Used, vm.Total
		snap.MemPct = vm.UsedPercent
		snap.SwapUsed, snap.SwapTotal = vm.SwapTotal-vm.SwapFree, vm.SwapTotal
	}
	if la, err := load.AvgWithContext(ctx); err == nil {
		snap.Load1, snap.Load5, snap.Load15 = la.Load1, la.Load5, la.Load15
	}
	if ioStats, err := gnet.IOCountersWithContext(ctx, false); err == nil && len(ioStats) > 0 {
		snap.NetIn, snap.NetOut = ioStats[0].BytesRecv, ioStats[0].BytesSent
	}
	if hostInfo, err := host.InfoWithContext(ctx); err == nil {
		snap.Uptime = hostInfo.Uptime
		snap.OS = hostInfo.OS
		snap.Hostname = hostInfo.Hostname
	}
	return snap
}

// Current 当前快照（HTTP 拉取用）：复用 ≤3s 的已有采样，避免每次请求都同步跑
// gopsutil + 全分区磁盘枚举（仪表盘首帧兜底与监控页轮询的重复开销）。
// WS 循环每 3s 也会刷新 last，两者共享同一份缓存。
func (s *Service) Current() *Snapshot {
	s.mu.RLock()
	last, at := s.last, s.lastAt
	s.mu.RUnlock()
	if last != nil && time.Since(at) < 3*time.Second {
		return last
	}
	snap := s.Snapshot()
	s.mu.Lock()
	s.last, s.lastAt = snap, time.Now()
	s.mu.Unlock()
	return snap
}

func (s *Service) Snapshot() *Snapshot {
	snap := s.snapshotRaw()
	if snap == nil {
		return &Snapshot{Time: time.Now()}
	}
	// 磁盘占用（容器 bind mount 兼容 + 设备去重，见 collectDisks）
	snap.Disks = collectDisks(context2())
	s.mu.RLock()
	prev := s.last
	s.mu.RUnlock()
	if prev != nil {
		dt := snap.Time.Sub(prev.Time).Seconds()
		if dt > 0 && prev.NetIn > 0 {
			snap.NetRateIn = float64(snap.NetIn-prev.NetIn) / dt
			snap.NetRateOut = float64(snap.NetOut-prev.NetOut) / dt
		}
	}
	return snap
}

// Processes 按需采集进程列表。不并入 3s 的 WS 广播：进程枚举比读 /proc/meminfo
// 贵得多，只有真正打开监控页/主机进程页时才需要。
func (s *Service) Processes(q procstat.Query) (*procstat.List, error) {
	return s.proc.Collect(context2(), q)
}

// History 历史采样（hours 小时内）。
func (s *Service) History(hours int) []model.MetricSample {
	if hours <= 0 {
		hours = 24
	}
	cut := time.Now().Add(-time.Duration(hours) * time.Hour)
	var rows []model.MetricSample
	s.db.Where("time > ?", cut).Order("time").Limit(4000).Find(&rows)
	return rows
}

var _ = runtime.GOOS
var _ = slog.Info

func context2() context.Context { return context.Background() }

// collectDisks 采集真实文件系统的磁盘占用。
// 容器（尤其 host/bind mount 部署）内 Partitions(false) 会把 bind mount 全部过滤、
// 根分区又是 overlay，可能导致结果为空 → 这里改用 all=true 后按真实文件系统白名单过滤，
// 同一设备只统计第一个挂载点（/ 与挂载 bind 同设备），仍为空时回退统计根分区。
func collectDisks(ctx context.Context) []Disk {
	realFS := map[string]bool{
		"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true,
		"zfs": true, "f2fs": true, "ntfs": true, "ntfs3": true, "vfat": true, "exfat": true,
	}
	seenDev := map[string]bool{}
	disks := []Disk{}
	appendDisk := func(p disk.PartitionStat) {
		if seenDev[p.Device] {
			return
		}
		du, err := disk.UsageWithContext(ctx, p.Mountpoint)
		if err != nil || du.Total == 0 {
			return
		}
		seenDev[p.Device] = true
		disks = append(disks, Disk{
			Device: p.Device, Mount: p.Mountpoint,
			Total: du.Total, Used: du.Used, UsedPct: du.UsedPercent,
		})
	}
	if parts, err := disk.PartitionsWithContext(ctx, true); err == nil {
		for _, p := range parts {
			if !realFS[p.Fstype] {
				continue
			}
			appendDisk(p)
		}
	}
	// 兜底：仍为空时至少统计根分区（如受限容器内挂载信息不可见）
	if len(disks) == 0 {
		if du, err := disk.UsageWithContext(ctx, "/"); err == nil && du.Total > 0 {
			disks = append(disks, Disk{Device: du.Fstype, Mount: "/", Total: du.Total, Used: du.Used, UsedPct: du.UsedPercent})
		}
	}
	return disks
}
