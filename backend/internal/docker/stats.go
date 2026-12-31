package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// ContainerStat 单个容器的资源占用快照（供项目卡片聚合展示）。
type ContainerStat struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Project    string  `json:"project"`    // com.docker.compose.project 标签
	ProjectDir string  `json:"projectDir"` // com.docker.compose.project.working_dir 标签（同目录多文件时按目录聚合）
	CPUPct     float64 `json:"cpuPct"`
	MemBytes   uint64  `json:"memBytes"`
	MemPct     float64 `json:"memPct"`
	Running    bool    `json:"running"`
}

const (
	maxStatsConcurrency = 8
	statsTimeout        = 15 * time.Second // 小于前端 30s；超时保留上一帧，不返回半份快照
)

// ContainersStats 在同一请求预算内列容器、采集统计；排队期间也响应取消。
func (s *Service) ContainersStats(parent context.Context) ([]ContainerStat, error) {
	cli, err := s.ready()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, statsTimeout)
	defer cancel()
	list, err := cli.ContainerList(ctx, container.ListOptions{All: false})
	if err != nil {
		return nil, err
	}
	out := make([]ContainerStat, len(list))
	var wg sync.WaitGroup
	for i, c := range list {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		case s.statsSlots <- struct{}{}:
		}
		out[i] = newContainerStat(c)
		wg.Go(func() {
			defer func() { <-s.statsSlots }()
			out[i].CPUPct, out[i].MemBytes, out[i].MemPct = readOneShotStats(ctx, cli, c.ID)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// newContainerStat 从容器摘要构造基础信息（名称/项目标签/状态）。
func newContainerStat(c types.Container) ContainerStat {
	name := ""
	if len(c.Names) > 0 {
		name = c.Names[0]
	}
	return ContainerStat{
		ID:         c.ID[:12],
		Name:       name,
		Project:    c.Labels["com.docker.compose.project"],
		ProjectDir: c.Labels["com.docker.compose.project.working_dir"],
		Running:    c.State == "running",
	}
}

// ContainerLiveStats 单个容器的实时资源快照（容器终端底部资源条）。
// CPU/Mem 为百分比（0-100），NetIn/NetOut 为 B/s，MemTxt 为「已用 / 上限」可读文本。
type ContainerLiveStats struct {
	CPU     float64 `json:"cpu"`
	Mem     float64 `json:"mem"`
	MemTxt  string  `json:"memTxt"`
	MemUsed uint64  `json:"memUsed"`
	NetIn   float64 `json:"netIn"`
	NetOut  float64 `json:"netOut"`
	Pids    uint64  `json:"pids"`
}

// ContainerSampler 单容器资源采样器：相邻两次采样做差分，得到 CPU 占用率与网络收发速率。
// 由 exec 终端 WS 按请求调用 Sample（无请求就不采样），不常驻后台。
type ContainerSampler struct {
	mu       sync.Mutex
	prevCPU  uint64
	prevSys  uint64
	prevIn   uint64
	prevOut  uint64
	prevTime time.Time
	hasPrev  bool
}

// NewContainerSampler 创建采样器（首次采样只建立基线，速率类字段为 0）。
func NewContainerSampler() *ContainerSampler { return &ContainerSampler{} }

// Sample 采集一帧并计算与上一帧的差分。容器已停止/不存在时返回错误。
func (s *Service) Sample(id string, sampler *ContainerSampler) (ContainerLiveStats, error) {
	cli, err := s.ready()
	if err != nil {
		return ContainerLiveStats{}, err
	}
	// 单帧采样带超时：daemon 卡住时不让调用方（WS 回推 goroutine）无限挂起。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := cli.ContainerStatsOneShot(ctx, id)
	if err != nil {
		return ContainerLiveStats{}, err
	}
	defer resp.Body.Close()
	var st container.StatsResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return ContainerLiveStats{}, err
	}
	out := ContainerLiveStats{
		Mem:     calcMemPct(&st),
		MemUsed: calcMemUsage(&st),
		MemTxt:  humanBytes(calcMemUsage(&st)) + " / " + humanBytes(st.MemoryStats.Limit),
		Pids:    st.PidsStats.Current,
	}
	// 网络：所有网卡累计（含 lo，容器内 lo 流量也是真实开销），跨网卡求和后差分。
	var rx, tx uint64
	for _, n := range st.Networks {
		rx += n.RxBytes
		tx += n.TxBytes
	}
	// CPU：优先用 daemon 随帧带回的 precpu_stats（docker stats --no-stream 口径，首帧即有值）；
	// 部分 runtime 不回填 precpu 时退回采样器相邻两帧差分。
	cores := float64(st.CPUStats.OnlineCPUs)
	if cores <= 0 {
		cores = float64(len(st.CPUStats.CPUUsage.PercpuUsage))
	}
	if pct, ok := cpuPctFromPre(&st, cores); ok {
		out.CPU = pct
	}
	cpuUsage := st.CPUStats.CPUUsage.TotalUsage
	sysUsage := st.CPUStats.SystemUsage
	now := st.Read
	if now.IsZero() {
		now = time.Now()
	}
	sampler.mu.Lock()
	if out.CPU == 0 && sampler.hasPrev {
		if du, ds := float64(cpuUsage-sampler.prevCPU), float64(sysUsage-sampler.prevSys); du > 0 && ds > 0 && cores > 0 {
			out.CPU = clampPct(du / ds * cores * 100)
		}
	}
	if sampler.hasPrev {
		if dt := now.Sub(sampler.prevTime).Seconds(); dt > 0 {
			out.NetIn = ratePerSec(rx, sampler.prevIn, dt)
			out.NetOut = ratePerSec(tx, sampler.prevOut, dt)
		}
	}
	sampler.prevCPU, sampler.prevSys = cpuUsage, sysUsage
	sampler.prevIn, sampler.prevOut = rx, tx
	sampler.prevTime, sampler.hasPrev = now, true
	sampler.mu.Unlock()
	return out, nil
}

// cpuPctFromPre 用帧内 precpu_stats 计算 CPU 占用率；daemon 未回填 precpu 时 ok=false。
func cpuPctFromPre(st *container.StatsResponse, cores float64) (float64, bool) {
	du := float64(st.CPUStats.CPUUsage.TotalUsage) - float64(st.PreCPUStats.CPUUsage.TotalUsage)
	ds := float64(st.CPUStats.SystemUsage) - float64(st.PreCPUStats.SystemUsage)
	if du <= 0 || ds <= 0 || cores <= 0 {
		return 0, false
	}
	return clampPct(du / ds * cores * 100), true
}

// readOneShotStats 读取单个容器的一帧 stats 并按 docker stats 公式计算 CPU%。
func readOneShotStats(ctx context.Context, cli *client.Client, id string) (float64, uint64, float64) {
	resp, err := cli.ContainerStatsOneShot(ctx, id)
	if err != nil {
		return 0, 0, 0
	}
	defer resp.Body.Close()
	var st container.StatsResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return 0, 0, 0
	}
	return calcCPUPct(&st), calcMemUsage(&st), calcMemPct(&st)
}

// calcCPUPct docker stats 公式：ΔcpuUsage / ΔsystemUsage × 在线核数 × 100。
func calcCPUPct(st *container.StatsResponse) float64 {
	du := float64(st.CPUStats.CPUUsage.TotalUsage - st.PreCPUStats.CPUUsage.TotalUsage)
	ds := float64(st.CPUStats.SystemUsage - st.PreCPUStats.SystemUsage)
	cores := float64(st.CPUStats.OnlineCPUs)
	if du <= 0 || ds <= 0 || cores <= 0 {
		return 0
	}
	return du / ds * cores * 100
}

// calcMemUsage 剔除 page cache 后的实际内存占用。
func calcMemUsage(st *container.StatsResponse) uint64 {
	usage := st.MemoryStats.Usage
	if cache, ok := st.MemoryStats.Stats["inactive_file"]; ok && cache < usage {
		usage -= cache
	}
	return usage
}

func calcMemPct(st *container.StatsResponse) float64 {
	limit := st.MemoryStats.Limit
	if limit == 0 {
		return 0
	}
	return float64(calcMemUsage(st)) / float64(limit) * 100
}

// ---- 采样器辅助 ----

// ratePerSec 字节差分速率（B/s）；计数器回绕（容器重启）时返回 0。
func ratePerSec(cur, prev uint64, dt float64) float64 {
	if cur < prev || dt <= 0 {
		return 0
	}
	return float64(cur-prev) / dt
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// humanBytes 人类可读字节数（与终端状态栏一致：1 位小数）。
func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
