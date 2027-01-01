package logmap

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	maxminddb "github.com/oschwald/maxminddb-golang"

	"zjpanel/backend/internal/pkg"
)

const maxMMDBBytes = 128 << 20 // GeoIP mmdb 最大允许 128MB

// Service 请求地图：增量解析 nginx access log（zjp 格式，兼容 combined），
// GeoIP 聚合国家/站点维度，环形窗口保存最近请求，SSE 逐条推送实时请求流。

type Entry struct {
	RequestID string  `json:"-"`
	IP        string  `json:"ip"`
	Country   string  `json:"country"`
	City      string  `json:"city,omitempty"` // 城市英文名（City 库有记录时；Country 库为空）
	Lat       float64 `json:"lat,omitempty"`
	Lon       float64 `json:"lon,omitempty"`
	Site      string  `json:"site"`
	Status    int     `json:"status"`
	Bytes     uint64  `json:"bytes"`
	Method    string  `json:"method"`
	Path      string  `json:"path"`
	// UA/Referer 仅用于「悬停流向 → 请求详情」：SSE detail=1 的订阅者才下发，
	// 普通摘要（仪表盘/轮询）剔除，避免每个连接都背负 UA 全长流量。
	UA      string    `json:"ua,omitempty"`
	Referer string    `json:"referer,omitempty"`
	Time    time.Time `json:"time"`
	// Masked 命中展示屏蔽规则（mask.go）：仅在 SSE 实时流里置位，前端据此画红色流线。
	// 摘要聚合中被屏蔽请求单独计入 Masked*，不进常规统计。
	Masked bool `json:"masked,omitempty"`
}

type CountryAgg struct {
	Country string  `json:"country"`
	Count   int64   `json:"count"`
	Bytes   uint64  `json:"bytes"`
	Percent float64 `json:"percent"`
}

type Summary struct {
	Minutes         int              `json:"minutes"`
	Total           int64            `json:"total"`
	Bytes           uint64           `json:"bytes"`
	Errors          int64            `json:"errors"`
	Countries       []CountryAgg     `json:"countries"`
	Cities          []CityAgg        `json:"cities"` // 城市级聚合（City 库有数据时）
	Sites           []SiteAgg        `json:"sites"`
	Statuses        map[string]int64 `json:"statuses"`
	Recent          []Entry          `json:"recent"`
	GeoLoaded       bool             `json:"geoLoaded"`
	ServerLoc       *[2]float64      `json:"serverLoc,omitempty"`     // 服务器位置 [经度, 纬度]（出口 IP 反查；City 库/在线反查，见 serverloc.go）
	ServerLocSource string           `json:"serverLocSource"`         // 位置来源：manual/online/geoip；空 = 未探测到（前端据此清缓存隐藏红点）
	ServerLocCity   string           `json:"serverLocCity,omitempty"` // 城市名（geoip/在线反查带出时）
	// 展示屏蔽（mask.go）：命中规则的请求不计入上述常规统计，只汇总到这里，
	// 前端展示「已屏蔽 N 条」并据此区分口径。Mask 含模式与两套规则（前端据此渲染）。
	Mask        MaskConfig `json:"mask"`
	MaskedTotal int64      `json:"maskedTotal"`
	MaskedBytes uint64     `json:"maskedBytes"`
	// MaskWarning 勾选了「真实拦截」但实际未生效的原因（GeoIP 缺失、图形未覆盖任何国家等）。
	// 由安全中心同步拦截状态时回填，前端据此显示「拦截未生效」而不是误导性的「拦截中」。
	MaskWarning string `json:"maskWarning,omitempty"`
	// Parse 日志解析健康度：total/failed/ratio 来自最近一次扫描。
	// 全量解析失败（日志格式不匹配）会在这里显灵，而不是只在地图上看不到流量。
	Parse LogParseHealth `json:"parse"`
}

type SiteAgg struct {
	Site      string    `json:"site"`
	Count     int64     `json:"count"`
	Bytes     uint64    `json:"bytes"`
	PathCount int       `json:"pathCount"`       // 窗口内不同路径种数（始终输出）
	Paths     []PathAgg `json:"paths,omitempty"` // 路径明细（仅 paths=1 时输出，按次数降序）
}

// PathAgg 站点内单条请求路径的聚合（完整地图页「站点请求树」用）。
type PathAgg struct {
	Path  string `json:"path"`
	Count int64  `json:"count"`
	Bytes uint64 `json:"bytes"`
}

// CityAgg 城市级聚合（bucket = 国家|城市|坐标 2 位小数；City 库同城坐标一致，质心回退城市为空）。
type CityAgg struct {
	City    string  `json:"city"` // en 名；空 = 国家质心（City 库无记录）
	Country string  `json:"country"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	Count   int64   `json:"count"`
	Bytes   uint64  `json:"bytes"`
}

// zjp 格式：ip - user [time] "request" status bytes "referer" "ua" srv=site
// combined：同上去掉 srv= 尾巴
//
// 引号字段允许反斜杠转义（(?:[^"\\]|\\.)*）：nginx log_format 默认 escape=default
// 会把字段内的 " 写成 \"。旧正则用 [^"]* 会在遇到 \" 时截断整行，
// 结果一个带裸引号的 URI/UA 就让该行静默丢弃——WAF/CC/爆破检测全部绕过。
var reLog = regexp.MustCompile(`^(\S+) - (\S+) \[([^\]]+)\] "((?:[^"\\]|\\.)*)" (\d{3}) (\d+|-) "((?:[^"\\]|\\.)*)" "((?:[^"\\]|\\.)*)"(?: srv=(\S+))?\s*$`)

// parseStat 单个日志文件的解析成功率：把「日志格式不匹配导致全量丢弃」
// 从静默失败变成可见告警（不会自动改配置，避免升级即改坏已部署的 nginx）。
type parseStat struct {
	total  int64
	failed int64
	warned time.Time
}

// LogParseHealth 日志解析健康度（随 Summary 一起下发，旧前端会忽略未知字段）。
// Abnormal=true 表示日志格式很可能与 zjp/combined 不匹配。
type LogParseHealth struct {
	Total    int64   `json:"total"`
	Failed   int64   `json:"failed"`
	Ratio    float64 `json:"ratio"`
	Abnormal bool    `json:"abnormal"`
}

type Service struct {
	cfg       *pkg.Config
	geo       *GeoIP
	mu        sync.Mutex
	ring      []Entry
	ringN     int // 容量
	head      int
	count     int64
	startedAt time.Time           // 服务启动时刻：仅此后发生的请求才算「实时」
	subs      map[chan Entry]bool // SSE 实时条目订阅者；value = 是否携带 UA/Referer 明细
	fast      int                 // 高优先级订阅者数（安全态势页）：>0 时扫描周期降到 1s
	consumers []*securityFeed     // 独立安全订阅，背压落在日志游标，不能丢旧保新
	lastQuery time.Time           // 最近一次 Summary 查询时刻（驱动扫描周期自适应）
	// 普通摘要、路径树各保留最新一份；不在写入锁内做聚合或等待其他读者。
	summaryCache summaryCache
	pathsCache   summaryCache
	// 增量解析游标
	replay   map[string]*replayIndex // 仅由扫描循环维护，重启时复用已验证的历史计数
	offsets  map[string]int64
	lastStat map[string]fileStat // 最近一次扫描时的文件 size/mtime：未变化直接跳过 open/read
	// parse 每个日志文件的解析统计（不持锁读写的只有这里，统一走 s.mu）
	parse map[string]*parseStat
	stop  chan struct{}
	once  sync.Once
	// 服务器位置状态（serverloc.go：手动指定/在线反查缓存，落盘 geoip/serverloc.json）
	locMu    sync.Mutex
	locState *serverLocState
	// 展示屏蔽配置（mask.go：off/block/allow 三种模式 + 国家/矩形/多边形，落盘 logmap/mask.json）。
	// 默认只影响地图展示与统计口径；开启 Enforce 后由安全中心同步为 nginx 真实拦截。
	maskMu       sync.RWMutex
	mask         *MaskConfig
	maskEnforcer func(MaskConfig) error
	// maskWarnFn 读取「真实拦截未生效原因」（安全中心持有 GeoIP/nginx 状态，logmap 不反向依赖它）。
	maskWarnFn func() string
}

// fileStat 用于判断日志文件是否发生变化（append 必然改变 size；轮转必然改变 size/mtime 之一）。
type fileStat struct {
	size int64
	mod  time.Time
}

func New(cfg *pkg.Config) *Service {
	ringN := cfg.LogmapRing
	if ringN <= 0 {
		ringN = 20000 // 默认 2 万条：空闲内存 ~3.4MB（此前 10 万条 ~17MB，对低占用部署偏大）
	}
	if ringN < 1000 {
		ringN = 1000
	}
	if ringN > 200000 {
		ringN = 200000
	}
	s := &Service{
		cfg: cfg, geo: NewGeoIP(cfg.DataDir),
		ringN: ringN, ring: make([]Entry, ringN), offsets: map[string]int64{}, lastStat: map[string]fileStat{}, stop: make(chan struct{}),
		startedAt: time.Now(), subs: map[chan Entry]bool{},
	}
	// 后台预热服务器位置（出口 IP 反查并落盘缓存）：首次打开地图页即有准确红点，
	// 不必等第一次 Summary 同步等在线接口
	go s.resolveServerLoc()
	s.loadMask() // 展示屏蔽规则（不存在则保持无屏蔽）
	return s
}

func (s *Service) Close() { s.once.Do(func() { close(s.stop) }) }

// Subscribe 注册实时条目订阅（SSE /api/logmap/stream）。
// 缓冲 256；消费慢时 push 侧丢最老保最新（实时流以「当前请求」为准），不阻塞日志解析。
func (s *Service) Subscribe() (<-chan Entry, func()) { return s.SubscribeDetail(false) }

// SubscribeDetail 同上，detail=true 时条目携带 UA/Referer（请求地图悬停明细用）。
// 两种订阅者共用同一份解析结果，按连接裁剪字段：摘要/仪表盘不付明细流量的成本。
func (s *Service) SubscribeDetail(detail bool) (<-chan Entry, func()) {
	ch := make(chan Entry, 256)
	s.mu.Lock()
	s.subs[ch] = detail
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}

// SubscribeFast 高优先级订阅（安全中心）：要求解析循环以 1s 周期扫描日志。
// 每条订阅独立计数，最后一个退订后自动回落到常规 5s/30s 周期。
func (s *Service) SubscribeFast(detail bool) (<-chan Entry, func()) {
	ch, unreg := s.SubscribeDetail(detail)
	s.mu.Lock()
	s.fast++
	s.mu.Unlock()
	return ch, func() {
		unreg()
		s.mu.Lock()
		if s.fast > 0 {
			s.fast--
		}
		s.mu.Unlock()
	}
}

type securityFeed struct {
	ch   chan Entry
	done chan struct{}
}

// SubscribeSecurity 与展示订阅隔离。消费滞后时暂停 tailFile 读下一行，剩余记录留在原日志。
// push 在锁外等消费者并同时监听关闭信号，不会阻塞页面读 ring 或服务退出。
func (s *Service) SubscribeSecurity() (<-chan Entry, func()) {
	f := &securityFeed{make(chan Entry, 2048), make(chan struct{})}
	s.mu.Lock()
	s.consumers = append(slices.Clone(s.consumers), f)
	s.fast++
	s.mu.Unlock()
	return f.ch, sync.OnceFunc(func() {
		close(f.done)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.fast--
		s.consumers = slices.DeleteFunc(slices.Clone(s.consumers), func(other *securityFeed) bool { return other == f })
	})
}

// SecuritySample 仅供服务端策略预演。跳过没有请求体副本的写请求，不对外返回原始样本。
func (s *Service) SecuritySample() []Entry {
	cut := time.Now().Add(-5 * time.Minute)
	out := make([]Entry, 0, 200)
	s.mu.Lock()
	for i := 0; i < s.ringN && len(out) < cap(out); i++ {
		e := s.ring[(s.head-1-i+s.ringN)%s.ringN]
		if e.Time.IsZero() {
			break
		}
		if !e.Time.Before(cut) && (e.Method == "GET" || e.Method == "HEAD") {
			out = append(out, e)
		}
	}
	s.mu.Unlock()
	// 多份站点日志按文件扫描，写入 ring 的次序不保证是请求次序。限流回放不能倒拨时间。
	slices.Reverse(out)
	slices.SortStableFunc(out, func(a, b Entry) int { return a.Time.Compare(b.Time) })
	return out
}

func (s *Service) SecurityBacklog() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, f := range s.consumers {
		n += len(f.ch)
	}
	return n
}

func (s *Service) push(e Entry) {
	s.mu.Lock()
	s.ring[s.head] = e
	s.head = (s.head + 1) % s.ringN
	s.count++
	// 启动前的历史条目（面板重启后首扫整份日志、日志轮转残留）只进 ring 供聚合统计，
	// 不进实时流——否则重启瞬间整份 access log 被当作「实时请求」推送（实时数虚高的根因）。
	// startedAt 按秒截断后再比较：日志时间戳只到整秒，同一秒内启动后落盘的请求
	// 若用原始纳秒值比较会被误判为历史条目而丢失（请求流偶发断条的边角）。
	if e.Time.Before(s.startedAt.Truncate(time.Second)) {
		s.mu.Unlock()
		return
	}
	for ch, detail := range s.subs {
		ev := e
		if !detail {
			// 不携带明细：UA/Referer 只在「悬停查看」的连接上有意义
			ev.UA, ev.Referer = "", ""
		}
		select {
		case ch <- ev:
		default:
			// 订阅者消费慢：丢最老一条再投一次，保证最新请求可见
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- ev:
			default:
			}
		}
	}
	feeds := s.consumers
	s.mu.Unlock()
	for _, f := range feeds {
		select {
		case f.ch <- e:
		case <-f.done:
		case <-s.stop:
			return
		}
	}
}

// Start 周期增量解析 access log。实时条目由 push 即时投递 SSE 订阅者（逐条，无批量延迟）；
// 聚合摘要由 /api/logmap/stream 的每个连接按 10s 周期自行推送。
// 扫描周期自适应：安全中心订阅时 1s（实时攻击感知必须有秒级输入），
// 普通 SSE 订阅/近期 Summary 查询 5s，完全空闲 30s——空闲时段不对日志目录做高频扫描。
func (s *Service) Start() {
	go func() {
		const slow, fast, realtime = 30 * time.Second, 5 * time.Second, 1 * time.Second
		for {
			delay := slow
			s.mu.Lock()
			busy := len(s.subs) > 0 || (!s.lastQuery.IsZero() && time.Since(s.lastQuery) < slow+5*time.Second)
			urgent := s.fast > 0
			s.mu.Unlock()
			if busy {
				delay = fast
			}
			if urgent {
				delay = realtime
			}
			select {
			case <-s.stop:
				return
			case <-time.After(delay):
				s.tailLogs()
			}
		}
	}()
}

// tailLogs 扫描日志目录所有 *.log，按文件偏移量增量解析新行。
// 文件 size/mtime 均未变化且已有读取游标时直接跳过（append 必然改变 size），
// 空闲时段对静止日志零 open/read。
func (s *Service) tailLogs() {
	entries, err := os.ReadDir(s.cfg.NginxLogsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		path := filepath.Join(s.cfg.NginxLogsDir, e.Name())
		fi, err := e.Info()
		if err != nil {
			s.tailFile(path)
			continue
		}
		s.mu.Lock()
		prev, has := s.lastStat[path]
		off := s.offsets[path]
		s.mu.Unlock()
		if has && off > 0 && prev.size == fi.Size() && prev.mod.Equal(fi.ModTime()) {
			continue
		}
		s.tailFile(path)
		// 记录扫描前的 stat：若扫描期间文件又追加，下次因 stat 不匹配必然重扫
		s.mu.Lock()
		s.lastStat[path] = fileStat{size: fi.Size(), mod: fi.ModTime()}
		s.mu.Unlock()
	}
}

func (s *Service) tailFile(path string) {
	// 重启只跳过已经验证、确定被后续记录覆盖的历史前缀；实时条目仍由 push 逐条分发。
	s.mu.Lock()
	off := s.offsets[path]
	s.mu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return
	}
	// 日志轮转（文件变小）→ 重置游标
	if fi.Size() < off {
		s.mu.Lock()
		s.offsets[path] = 0
		s.mu.Unlock()
		off = 0
	}
	index := s.openReplay(f, fi.Size(), off)
	before := index.current
	var skipped int64
	if off == 0 {
		// 首扫的健康度按整份文件计算；运行期的健康度仍只反映当次增量。
		skipped = before.Valid
		before = logPrefix{}
	}
	if _, err := f.Seek(index.current.Offset, io.SeekStart); err != nil {
		return
	}
	// 用 ReadSlice 而不是 Scanner：
	//  1) Scanner 不告诉调用方每行真实占了几字节，旧实现用 len(line)+1 假定一定带换行，
	//     遇到末尾半行就会把游标推到 size+1，之后整份日志永久右移 1 字节（IP 首字符被吃掉）。
	//  2) 这里只在「真读到换行」时推进游标，末尾残行留到下次补全后再解析。
	//  3) 超长行（无换行的垃圾数据）丢到下一个换行并推进游标，不让该文件永久卡死。
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		frag, rerr := r.ReadSlice('\n')
		if rerr == nil {
			index.consume(frag)
			line := strings.TrimSuffix(strings.TrimSuffix(string(frag), "\n"), "\r")
			if line != "" {
				index.current.Total++
				if e, ok := parseLine(line); ok {
					if e.Time.IsZero() {
						// 无法判定时间的记录沿用当前时间，不允许后续检查点跳过它。
						index.hash = nil
						e.Time = time.Now()
					}
					index.record(e.Time.Unix(), s.ringN)
					e.Country, e.City, e.Lat, e.Lon = s.lookupGeo(e.IP)
					s.push(e)
				} else {
					index.current.Failed++
				}
			}
			continue
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			index.consume(frag)
			for {
				more, e2 := r.ReadSlice('\n')
				index.consume(more)
				if !errors.Is(e2, bufio.ErrBufferFull) {
					if e2 != nil { // 超长行跨扫描，下一次从头解析时的行界可能不同
						index.hash = nil
					}
					break
				}
			}
			index.current.Failed++
			continue
		}
		// EOF 等：末尾残行（无换行）不推进游标，等日志被补全后再读。
		break
	}
	s.mu.Lock()
	s.count += skipped
	s.offsets[path] = index.current.Offset
	s.noteParseLocked(path, index.current.Total-before.Total, index.current.Failed-before.Failed)
	s.mu.Unlock()
	index.save()
}

// noteParseLocked 记录解析成功率并在异常时限频告警。需持 s.mu。
// 阀值取 20 行、失败占比 >50%：少量异常行（人写/扫描器乱造）不吵，
// 但日志格式整体不匹配（全量失败）会立刻可见。
func (s *Service) noteParseLocked(path string, total, failed int64) {
	if total == 0 && failed == 0 {
		return
	}
	if s.parse == nil {
		s.parse = map[string]*parseStat{}
	}
	st := s.parse[path]
	if st == nil {
		st = &parseStat{}
		s.parse[path] = st
	}
	st.total, st.failed = total, failed
	if total < 20 || float64(failed)/float64(total+failed) < 0.5 {
		return
	}
	if time.Since(st.warned) < 10*time.Minute {
		return
	}
	st.warned = time.Now()
	slog.Warn("日志解析失败比例异常，可能日志格式不匹配",
		"file", path, "total", total, "failed", failed,
		"hint", "站点 conf 需使用 log_format zjp（或 combined）并写 access_log ... zjp；地图与安全统计会因此失真")
}

// parseHealthLocked 汇总各文件的解析健康度。需持 s.mu。
func (s *Service) parseHealthLocked() LogParseHealth {
	var h LogParseHealth
	for _, st := range s.parse {
		h.Total += st.total
		h.Failed += st.failed
	}
	total := h.Total + h.Failed
	if total > 0 {
		h.Ratio = float64(h.Failed) / float64(total)
	}
	h.Abnormal = h.Total >= 20 && h.Ratio >= 0.5
	return h
}

// 首扫仍完整读取历史，保留统计、坏行比例和实时分界。常见的无转义标准行
// 直接切片，避免逐行执行正则并分配捕获组；其他格式统一交回 reLog 判断。
func plainLogFields(line string, fields *[10]string) bool {
	word := func(v string) bool { return v != "" && !strings.ContainsAny(v, " \t\n\f\r") }
	digits := func(v string) bool {
		for i := range len(v) {
			if v[i] < '0' || v[i] > '9' {
				return false
			}
		}
		return v != ""
	}
	cut := func(i int, sep string) bool {
		var ok bool
		fields[i], line, ok = strings.Cut(line, sep)
		return ok
	}
	quoted := func(i int) bool {
		return cut(i, `"`) && !strings.ContainsRune(fields[i], '\\')
	}
	if !cut(1, " - ") || !word(fields[1]) || !cut(2, " [") || !word(fields[2]) ||
		!cut(3, `] "`) || fields[3] == "" || strings.ContainsRune(fields[3], ']') ||
		!quoted(4) || !strings.HasPrefix(line, " ") {
		return false
	}
	line = line[1:]
	if !cut(5, " ") || len(fields[5]) != 3 || !digits(fields[5]) ||
		!cut(6, ` "`) || (fields[6] != "-" && !digits(fields[6])) ||
		!quoted(7) || !strings.HasPrefix(line, ` "`) {
		return false
	}
	line = line[2:]
	if !quoted(8) {
		return false
	}
	if line == "" {
		return true
	}
	var ok bool
	fields[9], ok = strings.CutPrefix(line, " srv=")
	return ok && word(fields[9])
}

const fallbackSite = "default"

// KnownSite 排除旧 combined 日志和默认虚拟主机的占位符，不能据此跨站累计封禁证据。
func KnownSite(site string) bool {
	return site != "" && site != "-" && site != "_" && site != fallbackSite
}

// SiteIPKey 是封禁证据、重试、累犯和执行回执的共同分区。空站点只表示明确选择了全局范围。
func SiteIPKey(site, ip string) string {
	if site == "" {
		return ip
	}
	return strings.ToLower(site) + "|" + ip
}

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func parseLine(line string) (Entry, bool) {
	var rid string
	// 只识别 nginx 在 srv 后生成的固定长度尾字段，兼容未修改的自管格式。
	if i := len(line) - 37; i > 0 && line[i:i+5] == " rid=" && requestIDPattern.MatchString(line[i+5:]) {
		rid = line[i+5:]
		line = line[:i]
	}
	var fields [10]string
	m := fields[:]
	if !plainLogFields(line, &fields) {
		m = reLog.FindStringSubmatch(line)
		if m == nil {
			return Entry{}, false
		}
	}
	e := Entry{RequestID: rid, IP: m[1], Method: "", Path: ""}
	// request: "GET /path HTTP/1.1"
	if method, rest, ok := strings.Cut(logUnescape(m[4]), " "); ok {
		e.Method = method
		e.Path, _, _ = strings.Cut(rest, " ")
	}
	status, _ := strconv.Atoi(m[5])
	e.Status = status
	if m[6] != "-" {
		b, _ := strconv.ParseUint(m[6], 10, 64)
		e.Bytes = b
	}
	// 请求详情用（dashboard 摘要会剔除）：限制长度，防止超长 UA/Referer 撑大环形窗口与 SSE 帧
	if m[7] != "-" {
		e.Referer = clip(logUnescape(m[7]), 512)
	}
	if m[8] != "-" {
		e.UA = clip(logUnescape(m[8]), 512)
	}
	if m[9] != "" {
		e.Site = m[9]
	} else {
		e.Site = fallbackSite
	}
	// 解析失败以零值告诉扫描器使用当前时间，不能将其当成历史记录跳过。
	e.Time, _ = time.Parse("02/Jan/2006:15:04:05 -0700", m[3])
	return e, true
}

// logUnescape 还原 nginx log_format 的转义（escape=default / escape=json 的字符集交集）：
// `"` `\\` `\n` `\r` `\t` 与 `\xHH`。只处理反斜杠序列，不含反斜杠的字段原样返回。
// 不还原 `\xHH` 会把中文 UA 变成字面量；不还原 `\"` 则整行根本匹配不上。
func logUnescape(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '"':
			b.WriteByte('"')
		case '\\':
			b.WriteByte('\\')
		case 'x':
			if i+2 < len(s) {
				if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
					continue
				}
			}
			b.WriteByte('x')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// clip 截断过长的日志字段（UA/Referer 可能远超正常长度），并保证截断处仍是合法 UTF-8。
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + "…"
}

// Summary 窗口聚合（minutes 分钟内；recent 条数）。
// lookupGeo 一次性查国家/城市/经纬度（Country 库无 location 时回退国家质心，保证飞线始终有起点；
// 无 city 记录时城市为空串，前端按国家名展示）。
func (s *Service) lookupGeo(ip string) (string, string, float64, float64) {
	country, city, ll := s.geo.LookupLocation(ip)
	if country == "unknown" {
		return country, "", 0, 0
	}
	if ll[0] != 0 || ll[1] != 0 {
		return country, city, ll[0], ll[1]
	}
	if c, ok := Centroids[country]; ok {
		// Centroids 存储为 [经度, 纬度]，Entry.Lat/Lon 语义为纬度/经度，必须对调
		return country, "", c[1], c[0] // 质心回退不带城市名，避免误导
	}
	return country, "", 0, 0
}

// Summary 窗口聚合（minutes 分钟内；recent 条数；withPaths 输出站点内路径明细，
// 供完整地图页「站点请求树」用——路径明细体积较大，常规摘要（仪表盘/SSE）不携带）。
func (s *Service) Summary(minutes, recent int, withPaths bool) *Summary {
	if recent <= 0 {
		recent = 100
	}
	cache := &s.summaryCache
	if withPaths {
		cache = &s.pathsCache
	}
	sum := cache.get(s, minutes, recent, withPaths)
	// 这些状态独立于日志版本：即使命中聚合缓存，也要返回最新配置和健康度。
	sum.GeoLoaded = s.geo.Loaded()
	s.mu.Lock()
	sum.Parse = s.parseHealthLocked()
	s.mu.Unlock()
	// 真实拦截未生效原因由安全中心提供（GeoIP 缺失/规则未覆盖国家）；未装配时为空。
	s.maskMu.RLock()
	warnFn := s.maskWarnFn
	s.maskMu.RUnlock()
	if warnFn != nil {
		sum.MaskWarning = warnFn()
	}
	// 服务器位置：手动指定 > GeoIP 城市级 > 在线反查（出口 IP，落盘缓存）> GeoIP 原始坐标
	// （可能是国家质心，仅大致位置）。数组按 [经度, 纬度] 输出（GeoJSON/echarts 惯例，
	// 前端 serverPoint 直接消费）；source 随之下发，前端据此标注红点精度
	if loc := s.resolveServerLoc(); loc != nil {
		sum.ServerLoc = &[2]float64{loc.Lon, loc.Lat}
		sum.ServerLocSource = loc.Source
		sum.ServerLocCity = loc.City
	}
	return sum
}

// 只缓存有界的常规请求。写入、屏蔽规则变动、窗口内最早一条（含被屏蔽条目）
// 过期，任一项都必须重算；不用固定 TTL，避免无流量时统计停留在旧窗口。
type summaryCache struct {
	mu          sync.Mutex
	version     int64
	mask        *MaskConfig
	cut, oldest time.Time
	sum         *Summary
}

func (c *summaryCache) get(s *Service, minutes, recent int, paths bool) *Summary {
	c.mu.Lock()
	defer c.mu.Unlock()
	mask := s.maskSnapshot()
	s.mu.Lock()
	s.lastQuery = time.Now()
	cut := s.lastQuery.Add(-time.Duration(minutes) * time.Minute)
	version := s.count
	if c.sum != nil && c.sum.Minutes == minutes && c.version == version && c.mask == mask &&
		recent <= 100 && !cut.Before(c.cut) && (c.oldest.IsZero() || !c.oldest.Before(cut)) {
		s.mu.Unlock()
		return c.sum.copyForReader(recent)
	}
	entries, oldest := s.windowLocked(cut)
	s.mu.Unlock()
	sum := aggregate(entries, cut, minutes, max(100, recent), paths, mask)
	if recent > 100 {
		return sum
	}
	c.version, c.mask, c.cut, c.oldest, c.sum = version, mask, cut, oldest, sum
	return sum.copyForReader(recent)
}

// HTTP 出口会按 detail 原地裁剪 UA/Referer，不能与其他连接共享可写结果。
func (sum *Summary) copyForReader(recent int) *Summary {
	out := *sum
	out.Recent = slices.Clone(sum.Recent[:min(recent, len(sum.Recent))])
	out.Statuses = maps.Clone(sum.Statuses)
	out.Countries = slices.Clone(sum.Countries)
	out.Cities = slices.Clone(sum.Cities)
	out.Sites = slices.Clone(sum.Sites)
	for i := range out.Sites {
		out.Sites[i].Paths = slices.Clone(out.Sites[i].Paths)
	}
	return &out
}

// 多站点日志允许轻微乱序，沿用连续 64 条过期才停的边界。先确定跨度，
// 再按环形分界至多复制两段；避免持锁逐条 append、扩容和重复拷贝。
func (s *Service) windowLocked(cut time.Time) ([]Entry, time.Time) {
	var oldest time.Time
	span, stale := 0, 0
	for i := 0; i < s.ringN; i++ {
		t := s.ring[(s.head-1-i+s.ringN)%s.ringN].Time
		if t.IsZero() {
			break
		}
		if t.Before(cut) {
			stale++
			if stale == 64 {
				break
			}
			continue
		}
		stale = 0
		span = i + 1
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	entries := make([]Entry, span)
	start := (s.head - span + s.ringN) % s.ringN
	n := copy(entries, s.ring[start:])
	copy(entries[n:], s.ring[:s.head])
	return entries, oldest
}

func aggregate(entries []Entry, cut time.Time, minutes, recent int, withPaths bool, mask *MaskConfig) *Summary {
	sum := &Summary{
		Minutes: minutes, Countries: []CountryAgg{}, Cities: []CityAgg{}, Sites: []SiteAgg{},
		Statuses: map[string]int64{}, Recent: make([]Entry, 0, min(recent, len(entries))),
		Mask: MaskConfig{Mode: MaskModeOff},
	}
	if mask != nil {
		sum.Mask = *mask
	}
	countries := map[string]*CountryAgg{}
	sites := map[string]*SiteAgg{}
	sitePaths := map[string]map[string]*PathAgg{}
	cities := map[string]*CityAgg{}
	type location struct {
		country, city string
		lat, lon      float64
	}
	locations := map[location]*CityAgg{}
	statuses := map[int]int64{}
	// 倒序只收前 recent 条未屏蔽明细，其余只累计统计。
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Time.Before(cut) { // 多文件间的乱序旧条目
			continue
		}
		if mask.masked(e) {
			sum.MaskedTotal++
			sum.MaskedBytes += e.Bytes
			continue
		}
		if len(sum.Recent) < recent {
			sum.Recent = append(sum.Recent, e)
		}
		sum.Total++
		sum.Bytes += e.Bytes
		if e.Status >= 400 {
			sum.Errors++
		}
		statuses[e.Status/100]++
		ca := countries[e.Country]
		if ca == nil {
			ca = &CountryAgg{Country: e.Country}
			countries[e.Country] = ca
		}
		ca.Count++
		ca.Bytes += e.Bytes
		sa := sites[e.Site]
		if sa == nil {
			sa = &SiteAgg{Site: e.Site}
			sites[e.Site] = sa
		}
		sa.Count++
		sa.Bytes += e.Bytes
		// 路径维度：pathCount 始终累计（体积小）；明细仅在 withPaths 时保留
		pathKey := e.Path
		if pathKey == "" {
			pathKey = "-"
		}
		pm := sitePaths[e.Site]
		if pm == nil {
			pm = map[string]*PathAgg{}
			sitePaths[e.Site] = pm
		}
		if withPaths {
			pa := pm[pathKey]
			if pa == nil {
				pa = &PathAgg{Path: pathKey}
				pm[pathKey] = pa
			}
			pa.Count++
			pa.Bytes += e.Bytes
		} else {
			pm[pathKey] = nil // 普通摘要只需去重计数，不为每条路径分配明细。
		}
		// 同一地点只做一次浮点格式化。不同原始坐标仍按两位小数合并。
		loc := location{e.Country, e.City, e.Lat, e.Lon}
		cia := locations[loc]
		if cia == nil {
			ck := fmt.Sprintf("%s|%s|%.2f,%.2f", e.Country, e.City, e.Lat, e.Lon)
			cia = cities[ck]
			if cia == nil {
				cia = &CityAgg{City: e.City, Country: e.Country, Lat: e.Lat, Lon: e.Lon}
				cities[ck] = cia
			}
			locations[loc] = cia
		}
		cia.Count++
		cia.Bytes += e.Bytes
	}
	for code, count := range statuses {
		sum.Statuses[strconv.Itoa(code)+"xx"] = count
	}
	for _, ca := range countries {
		if sum.Total > 0 {
			ca.Percent = float64(ca.Count) / float64(sum.Total) * 100
		}
		sum.Countries = append(sum.Countries, *ca)
	}
	for _, cia := range cities {
		sum.Cities = append(sum.Cities, *cia)
	}
	sort.Slice(sum.Cities, func(i, j int) bool { return sum.Cities[i].Count > sum.Cities[j].Count })
	if len(sum.Cities) > 500 {
		sum.Cities = slices.Clone(sum.Cities[:500])
	}
	// 站点输出：按次数降序（此前 map 遍历顺序随机，仪表盘「站点分布」顺序不稳定）；
	// 路径明细仅 withPaths 时携带，按次数降序、单站点最多 30 条，站点最多 100 个。
	for _, sa := range sites {
		sa.PathCount = len(sitePaths[sa.Site])
		sum.Sites = append(sum.Sites, *sa)
	}
	sort.Slice(sum.Sites, func(i, j int) bool { return sum.Sites[i].Count > sum.Sites[j].Count })
	if len(sum.Sites) > 100 {
		sum.Sites = slices.Clone(sum.Sites[:100])
	}
	if withPaths {
		for i := range sum.Sites { // 注意：SiteAgg 是值切片，必须按下标写回
			for _, pa := range sitePaths[sum.Sites[i].Site] {
				sum.Sites[i].Paths = append(sum.Sites[i].Paths, *pa)
			}
			sort.Slice(sum.Sites[i].Paths, func(a, b int) bool { return sum.Sites[i].Paths[a].Count > sum.Sites[i].Paths[b].Count })
			if len(sum.Sites[i].Paths) > 30 {
				sum.Sites[i].Paths = slices.Clone(sum.Sites[i].Paths[:30])
			}
		}
	}
	return sum
}

// GeoIPLoaded 是否已加载 GeoIP 库（安全中心据此判断能否按国家封禁）。
func (s *Service) GeoIPLoaded() bool { return s.geo.Loaded() }

func (s *Service) GeoIPInfo() map[string]any {
	return map[string]any{
		"loaded": s.geo.Loaded(), "path": s.geo.Path(), "size": s.geo.MMDBSize(),
	}
}

// SaveMMDB 校验上传的 mmdb 格式有效后保存并重载。
func (s *Service) SaveMMDB(data []byte) error {
	if int64(len(data)) > maxMMDBBytes {
		return fmt.Errorf("GeoIP 文件过大（上限 128MB）")
	}
	_ = os.MkdirAll(filepath.Dir(s.geo.Path()), 0o755)
	tmp := s.geo.Path() + ".upload.tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := validateMMDBFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.geo.Path()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.geo.Reload()
	return nil
}

func validateMMDBFile(p string) error {
	db, err := maxminddb.Open(p)
	if err != nil {
		return fmt.Errorf("无效的 MaxMind mmdb 文件: %w", err)
	}
	_ = db.Close()
	return nil
}

// validateDownloadURL 校验 GeoIP 下载地址（仅允许 HTTPS 公网地址，防 SSRF 探测内网/元数据服务）。
func validateDownloadURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return fmt.Errorf("仅允许 https:// 公网下载地址")
	}
	ips, err := net.LookupIP(u.Hostname())
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("无法解析下载域名: %s", u.Hostname())
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("禁止从内网或本机地址下载: %s", ip.String())
		}
	}
	return nil
}

// DownloadMMDB 自动下载 GeoLite2-City（公开镜像，可关）。City 库为 Country 超集，
// 含经纬度（请求地图「请求方→服务器」真实流向依赖），Country 库无 location 字段。
func (s *Service) DownloadMMDB(rawURL string) error {
	if rawURL == "" {
		// P3TERX/GeoLite.mmdb 公开镜像（jsdelivr 旧地址已失效，改用 raw.githubusercontent 稳定分支）
		rawURL = "https://raw.githubusercontent.com/P3TERX/GeoLite.mmdb/download/GeoLite2-City.mmdb"
	}
	if err := validateDownloadURL(rawURL); err != nil {
		return err
	}
	client := &http.Client{
		Timeout: 120 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			return validateDownloadURL(req.URL.String())
		},
	}
	resp, err := client.Get(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}
	_ = os.MkdirAll(filepath.Dir(s.geo.Path()), 0o755)
	tmp := s.geo.Path() + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxMMDBBytes+1))
	_ = f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if n > maxMMDBBytes {
		_ = os.Remove(tmp)
		return fmt.Errorf("下载文件超出 128MB 限制")
	}
	if err := validateMMDBFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.geo.Path()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.geo.Reload()
	return nil
}
