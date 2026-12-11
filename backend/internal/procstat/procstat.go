// Package procstat 采集进程列表（htop/top 口径），面板本机与 Agent 主机共用。
//
// 设计要点：
//   - CPU% 用「两次采集之间的 CPU 时间差 / 墙钟差」计算，单核满载 = 100%，
//     因此多线程进程可能超过 100%（与 htop 一致）；首次见到的进程用自启动以来的
//     平均值兜底，第二次采集起即为实时值。
//   - 网络上下行与磁盘读写同样是「两次采集之间的字节差 / 墙钟差」；网络字节由平台
//     采样器提供（Linux inet_diag / Windows ETW / macOS nettop），磁盘读写走各平台
//     进程 I/O 计数器。两者都按 PID 累计，差分在 Collector 内完成。
//   - 只读采样，不提供结束进程能力；采集本身在调用方按需触发。
//   - 容器内默认只能看到容器自身进程（PID 命名空间隔离），通过 /proc/self/status
//     的 NSpid 层数识别并回传 PIDNamespaceIsolated，供 UI 提示开启 pid: host。
package procstat

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

// Info 单个进程的展示信息。
type Info struct {
	PID       int32   `json:"pid"`
	PPID      int32   `json:"ppid"`
	Name      string  `json:"name"`
	Cmdline   string  `json:"cmdline"`
	User      string  `json:"user"`
	State     string  `json:"state"`
	CPU       float64 `json:"cpu"`    // 单核 100% 口径，可 >100
	MemPct    float64 `json:"memPct"` // RSS / 物理内存
	RSS       uint64  `json:"rss"`
	Threads   int32   `json:"threads"`
	StartedAt int64   `json:"startedAt"` // 毫秒时间戳，0 表示未知
	NetIn     float64 `json:"netIn"`     // 下载速率 B/s（接收）
	NetOut    float64 `json:"netOut"`    // 上传速率 B/s（发送）
	DiskRead  float64 `json:"diskRead"`  // 磁盘读速率 B/s（文件 I/O）
	DiskWrite float64 `json:"diskWrite"` // 磁盘写速率 B/s（文件 I/O）
}

// Query 排序/过滤/分页参数。服务端执行，避免大列表整包下发。
type Query struct {
	Sort   string // cpu | mem | net | disk | pid | name，默认 cpu
	Desc   bool   // 默认 true
	Limit  int    // 默认 200，上限 1000
	Search string // 匹配进程名 / 命令行 / PID / 用户，忽略大小写
}

// List 一次采集结果。
type List struct {
	Processes            []Info    `json:"processes"`
	CPUCount             int       `json:"cpuCount"`
	MemTotal             uint64    `json:"memTotal"`
	Total                int       `json:"total"` // 过滤后的进程数
	All                  int       `json:"all"`   // 本次可见的进程总数
	UpdatedAt            time.Time `json:"updatedAt"`
	PIDNamespaceIsolated bool      `json:"pidNamespaceIsolated"`
	// NetSupported 为 false 时前端不展示网速列（当前环境拿不到按进程的网络字节，
	// 例如非 root 运行、Windows 未以管理员/服务身份启动）。磁盘读写列始终可用。
	NetSupported bool `json:"netSupported"`
}

// Collector 持有上一次采样的 CPU 时间，用于计算两次采样之间的 CPU 占用。
// 并发安全；同一份 Collector 应被长期复用，否则 CPU% 每次都会退化为生命周期平均值。
type Collector struct {
	mu      sync.Mutex
	prev    map[int32]cpuSample
	prevNet map[int32]netSample
	prevIO  map[int32]ioSample
	lastAt  time.Time
	visible bool // 可见的宿主机进程（容器 + pid: host 时为 true）
	net     netSampler
	closers []func()

	cachedAt    time.Time
	cached      []Info // 最近一次真正采样的完整结果（含 CPU%）
	cachedCPU   int
	cachedMem   uint64
	cachedNetOK bool
}

// cacheTTL 两次真正采样的最小间隔：短时间内的排序/搜索切换或多端轮询复用同一份
// 采样，避免用 0.1s 的窗口算 CPU%（会让所有进程显示 0%），也省掉重复遍历 /proc。
const cacheTTL = 800 * time.Millisecond

type cpuSample struct {
	cpuTime   float64 // User+System+Nice，单位秒
	startedAt int64   // 毫秒，用于识别 PID 复用
}

// netSample 进程累计网络字节（采样器会话内单调递增）。
type netSample struct {
	in, out   uint64
	startedAt int64 // 毫秒，用于识别 PID 复用
}

// ioSample 进程累计磁盘读写字节。
type ioSample struct {
	read, write uint64
	startedAt   int64
}

func NewCollector() *Collector {
	c := &Collector{prev: map[int32]cpuSample{}, visible: !pidNamespaceIsolated()}
	c.net = newNetSampler()
	return c
}

// Close 释放平台采样器（Windows ETW 会话、macOS 子进程等）。
func (c *Collector) Close() {
	if c.net != nil {
		c.net.Close()
	}
}

// Collect 采集并按 Query 返回。ctx 只约束一次采集，不跨调用保存。
func (c *Collector) Collect(ctx context.Context, q Query) (*List, error) {
	q = normalizeQuery(q)
	now := time.Now()

	c.mu.Lock()
	if !c.cachedAt.IsZero() && now.Sub(c.cachedAt) < cacheTTL {
		cached, at, cores, memTotal, visible, supported := c.cached, c.cachedAt, c.cachedCPU, c.cachedMem, c.visible, c.cachedNetOK
		c.mu.Unlock()
		return buildList(cached, q, at, cores, memTotal, visible, supported), nil
	}
	prev := c.prev
	prevNet := c.prevNet
	prevIO := c.prevIO
	prevAt := c.lastAt
	visible := c.visible
	c.mu.Unlock()

	// 长时间空闲后（页面重新打开）：上一个采样点已经太远，差分得到的是「平均值」
	// 或 0，直接当没有历史，让所有进程走生命周期平均值兜底。
	if !prevAt.IsZero() && now.Sub(prevAt) > 120*time.Second {
		prev = map[int32]cpuSample{}
		prevNet = map[int32]netSample{}
		prevIO = map[int32]ioSample{}
		prevAt = time.Time{}
	}

	numCPU := runtime.NumCPU()
	memTotal := uint64(0)
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		memTotal = vm.Total
	}

	procs, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return nil, err
	}

	wall := now.Sub(prevAt).Seconds()
	fresh := prevAt.IsZero() // 首次采样：不差分，用生命周期平均值兜底
	next := make(map[int32]cpuSample, len(procs))
	nextIO := make(map[int32]ioSample, len(procs))
	pids := make([]int32, 0, len(procs))
	all := make([]Info, 0, len(procs))

	for _, p := range procs {
		pid := p.Pid
		if pid <= 0 {
			continue
		}
		info := Info{PID: pid}

		if name, err := p.Name(); err == nil {
			info.Name = name
		}
		if cmd, err := p.Cmdline(); err == nil {
			info.Cmdline = trimRunes(cmd, 200)
		}
		if info.Name == "" && info.Cmdline == "" {
			continue // 已退出的进程（/proc 目录刚消失）不值得展示
		}
		if ppid, err := p.Ppid(); err == nil {
			info.PPID = ppid
		}
		info.User = processUser(p)
		if st, err := p.Status(); err == nil && len(st) > 0 {
			info.State = st[0]
		}
		info.Threads = processThreads(p)
		if ct, err := p.CreateTime(); err == nil && ct > 0 {
			info.StartedAt = ct
		}
		if mi, err := p.MemoryInfo(); err == nil && mi != nil {
			info.RSS = mi.RSS
			if memTotal > 0 {
				info.MemPct = round1(float64(mi.RSS) / float64(memTotal) * 100)
			}
		}
		if info.MemPct == 0 {
			if pct, err := p.MemoryPercent(); err == nil {
				info.MemPct = round1(float64(pct))
			}
		}

		var cpuTime float64
		if ts, err := p.Times(); err == nil && ts != nil {
			cpuTime = ts.User + ts.System + ts.Nice
		}
		next[pid] = cpuSample{cpuTime: cpuTime, startedAt: info.StartedAt}

		if old, ok := prev[pid]; ok && old.startedAt == info.StartedAt {
			if !fresh && cpuTime >= old.cpuTime {
				// 不除以核心数：单核跑满 = 100%，与 htop 一致（多线程进程可 >100%）。
				info.CPU = round1((cpuTime - old.cpuTime) / wall * 100)
			}
		} else if info.StartedAt > 0 {
			// 首次见到的进程：用自启动以来的平均负载兜底，避免出现 0% 的假象。
			if life := now.UnixMilli() - info.StartedAt; life > 1000 {
				info.CPU = round1(cpuTime / (float64(life) / 1000) * 100)
			}
		}

		// 磁盘读写：进程 I/O 计数器（Linux /proc/pid/io、Windows IO_COUNTERS、macOS rusage）。
		// 首次见到时同样用生命周期均值兜底，避免刚打开页面全为 0。
		if rd, wr, ok := processIO(p); ok {
			nextIO[pid] = ioSample{read: rd, write: wr, startedAt: info.StartedAt}
			if old, ok := prevIO[pid]; ok && old.startedAt == info.StartedAt {
				if !fresh && rd >= old.read && wr >= old.write {
					info.DiskRead = math.Round(float64(rd-old.read) / wall)
					info.DiskWrite = math.Round(float64(wr-old.write) / wall)
				}
			} else if life := now.UnixMilli() - info.StartedAt; info.StartedAt > 0 && life > 1000 {
				info.DiskRead = math.Round(float64(rd) / (float64(life) / 1000))
				info.DiskWrite = math.Round(float64(wr) / (float64(life) / 1000))
			}
		}

		all = append(all, info)
		pids = append(pids, pid)
	}

	// 网络字节由平台采样器统一累积后按 PID 下发；差分与速率换算在 Collector 统一做。
	netNow, netOK := c.sampleNet(pids)
	nextNet := make(map[int32]netSample, len(all))
	for i := range all {
		info := &all[i]
		cur, ok := netNow[info.PID]
		if !ok {
			continue
		}
		nextNet[info.PID] = netSample{in: cur.in, out: cur.out, startedAt: info.StartedAt}
		if old, ok := prevNet[info.PID]; ok && old.startedAt == info.StartedAt {
			if !fresh && cur.in >= old.in && cur.out >= old.out {
				info.NetIn = math.Round(float64(cur.in-old.in) / wall)
				info.NetOut = math.Round(float64(cur.out-old.out) / wall)
			}
		}
	}

	c.mu.Lock()
	c.prev = next
	c.prevNet = nextNet
	c.prevIO = nextIO
	c.lastAt = now
	c.cached = all
	c.cachedAt = now
	c.cachedCPU = numCPU
	c.cachedMem = memTotal
	c.cachedNetOK = netOK
	c.mu.Unlock()

	return buildList(all, q, now, numCPU, memTotal, visible, netOK), nil
}

// buildList 在采样结果上做过滤/排序/截断。每次都复制切片：缓存结果会被多个
// 请求并发读取，排序不能原地改缓存。
func buildList(all []Info, q Query, at time.Time, cores int, memTotal uint64, visible, netOK bool) *List {
	matched := make([]Info, 0, len(all))
	for _, p := range all {
		if q.Search == "" || p.matches(q.Search) {
			matched = append(matched, p)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		c := compare(matched[i], matched[j], q.Sort)
		if q.Desc {
			return c > 0
		}
		return c < 0
	})

	total := len(matched)
	if len(matched) > q.Limit {
		matched = matched[:q.Limit]
	}

	return &List{
		Processes:            matched,
		CPUCount:             cores,
		MemTotal:             memTotal,
		Total:                total,
		All:                  len(all),
		UpdatedAt:            at,
		PIDNamespaceIsolated: !visible,
		NetSupported:         netOK,
	}
}

func normalizeQuery(q Query) Query {
	switch q.Sort {
	case "cpu", "mem", "net", "disk", "pid", "name":
	default:
		q.Sort = "cpu"
	}
	if q.Limit <= 0 {
		q.Limit = 200
	}
	if q.Limit > 1000 {
		q.Limit = 1000
	}
	q.Search = strings.ToLower(strings.TrimSpace(q.Search))
	return q
}

func (p Info) matches(s string) bool {
	if strings.Contains(strings.ToLower(p.Name), s) ||
		strings.Contains(strings.ToLower(p.Cmdline), s) ||
		strings.Contains(strings.ToLower(p.User), s) {
		return true
	}
	return strings.Contains(strconv.Itoa(int(p.PID)), s)
}

func compare(a, b Info, key string) int {
	switch key {
	case "mem":
		if a.RSS != b.RSS {
			return cmpUint(a.RSS, b.RSS)
		}
		return cmpFloat(a.CPU, b.CPU)
	case "net":
		if a.NetIn+a.NetOut != b.NetIn+b.NetOut {
			return cmpFloat(a.NetIn+a.NetOut, b.NetIn+b.NetOut)
		}
		return cmpFloat(a.CPU, b.CPU)
	case "disk":
		if a.DiskRead+a.DiskWrite != b.DiskRead+b.DiskWrite {
			return cmpFloat(a.DiskRead+a.DiskWrite, b.DiskRead+b.DiskWrite)
		}
		return cmpFloat(a.CPU, b.CPU)
	case "pid":
		return cmpInt(int64(a.PID), int64(b.PID))
	case "name":
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmpInt(int64(a.PID), int64(b.PID))
	default: // cpu
		if a.CPU != b.CPU {
			return cmpFloat(a.CPU, b.CPU)
		}
		return cmpUint(a.RSS, b.RSS)
	}
}

func cmpInt(a, b int64) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	default:
		return 0
	}
}

func cmpUint(a, b uint64) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	default:
		return 0
	}
}

func cmpFloat(a, b float64) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	default:
		return 0
	}
}

func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

// trimRunes 按字符截断，避免把 UTF-8 序列截断成乱码。
func trimRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// processThreads 返回线程数。Windows 上 gopsutil 的 NumThreads 每次都会枚举
// 全系统线程（353 个进程实测 4.2s），与轮询不相容，故 Windows 不采集（前端显示 -）。
func processThreads(p *process.Process) int32 {
	if runtime.GOOS == "windows" {
		return 0
	}
	n, _ := p.NumThreads()
	return n
}

// processUser 返回进程所属用户。Windows 上 gopsutil 的 Username 会对每个进程
// 调 LookupAccount 解析 SID（域环境可达上百毫秒），几百个进程能拖到秒级，与
// 轮询节奏不相容，因此 Windows 上不解析用户（后续如需可按 SID 缓存映射）。
func processUser(p *process.Process) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	user, _ := p.Username()
	return user
}

// pidNamespaceIsolated 判断当前进程是否只能看到自己所在的 PID 命名空间
// （容器默认私有 PID ns，进程列表里看不到宿主机其它进程）。
//
// 不能只靠 NSpid：容器内的 /proc 由容器自身挂载，左端就是容器根命名空间，
// NSpid 只列一层；实测容器里 PID 1 就是面板自己，而 NSpid 仍然只有一个值。
// 三路信号任一成立即判定隔离：
//  1. 自身就是 PID 1（容器 init 直接跑面板）；
//  2. NSpid 列出多层（宿主机挂载 procfs / 嵌套命名空间）；
//  3. /proc/1 是容器 init 代理（tini/dumb-init/… 或就是面板自己的进程名）。
func pidNamespaceIsolated() bool {
	selfName := ""
	if exe, err := os.Executable(); err == nil {
		selfName = filepath.Base(exe)
	}
	return isolatedFromPIDNamespace(os.Getpid(), readFileText("/proc/self/status"), readFileText("/proc/1/comm"), selfName)
}

// initProxies 常见容器 init 代理：出现即说明 /proc/1 位于容器的 PID 命名空间。
var initProxies = map[string]bool{
	"tini": true, "dumb-init": true, "docker-init": true,
	"catatonit": true, "podman-init": true, "s6-svscan": true,
}

func isolatedFromPIDNamespace(pid int, status, pid1Comm, selfName string) bool {
	if pid == 1 {
		return true
	}
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "NSpid:") && len(strings.Fields(strings.TrimPrefix(line, "NSpid:"))) > 1 {
			return true
		}
	}
	comm := strings.TrimSpace(pid1Comm)
	if comm == "" {
		return false // 读不到 /proc/1（非 Linux / 权限受限）：按可见处理
	}
	if initProxies[comm] {
		return true
	}
	return selfName != "" && comm == selfName
}

func readFileText(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// ---- 平台采样器 ----

// netCounter 平台采样器给出的累计收发字节（自采样器首次观测起）。
type netCounter struct{ in, out uint64 }

// netSampler 是平台级「按进程累计网络字节」采样器：Linux 读内核 inet_diag，
// Windows 消费 ETW Kernel-Network 事件，macOS 采样 nettop。
// Sample 需并发安全（多请求可能同时触发采集）；pids 是本轮可见进程，用于清理已退出进程。
type netSampler interface {
	// Sample 返回每个进程的累计收发字节；supported=false 表示当前环境无法提供。
	Sample(pids []int32) (map[int32]netCounter, bool)
	Close()
}

func (c *Collector) sampleNet(pids []int32) (map[int32]netCounter, bool) {
	if c.net == nil {
		return nil, false
	}
	return c.net.Sample(pids)
}

// processIO 读取进程累计的磁盘读写字节（各平台进程 I/O 计数器）。
// 无权限或进程刚好退出时返回 ok=false，对应列留空而不是报错。
func processIO(p *process.Process) (read, write uint64, ok bool) {
	io, err := p.IOCounters()
	if err != nil || io == nil {
		return 0, 0, false
	}
	return io.ReadBytes, io.WriteBytes, true
}
