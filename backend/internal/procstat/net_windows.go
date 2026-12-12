//go:build windows && (amd64 || arm64)

package procstat

import (
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 按进程网络字节：订阅 ETW 的 Microsoft-Windows-Kernel-Network 实时会话，
// 事件里带「进程 PID + 本次传输字节数」，按 PID 累加。事件号与正文的解析在
// net_event.go（平台无关，有单测）。
//
// 这个采样器里有几个「错了也不报错」的坑，v1.20.1 之前网速恒为 0 就是前两个造成的：
//   - **回调模式**：ProcessTraceMode 必须是 PROCESS_TRACE_MODE_EVENT_RECORD
//     （0x10000000）；误写成 0x1000（RAW_TIMESTAMP）时 ETW 按经典 EVENT_TRACE
//     回调，读出来全是错位字段（看得到回调、但一个事件都认不出）。
//   - **结构体布局**：TRACE_LOGFILE_HEADER 里 StartBuffers/PointerSize/EventsLost/
//     CpuSpeedInMHz 与 LogInstanceGuid 是联合体，不能另起字段；多写这 24 字节会让
//     EVENT_TRACE_LOGFILEW 的 EventRecordCallback 被 ETW 读成 NULL，回调永不触发。
//   - **投递节奏**：FlushTimer 为 0 时，实时会话要等缓冲区攒满才把事件交给消费者；
//     页面每 3 秒轮询，看到的就是「很久 0 → 突然一个尖峰」。这里设 1 秒。
//   - **结构体保活**：OpenTraceW 只保存 EVENT_TRACE_LOGFILEW 的指针，Go 侧必须自己
//     持有（s.logfile），否则 GC 回收后 ETW 读到野指针。
//
// 权限：创建实时 ETW 会话需要管理员（Agent 服务是 LocalSystem，天然满足；面板本机
// 查看需以管理员启动）。拿不到权限时 supported=false，前端隐藏网速列。
// 结构与常量来自 Windows SDK（evntrace.h / evntcons.h），按 x64/arm64 布局对齐；
// 32 位构建走 net_windows_legacy.go 的「不支持」实现。

// kernelNetworkProviderID = {7dd42a49-5329-4832-8dfd-43d979153a88}
var kernelNetworkProviderID = windows.GUID{
	Data1: 0x7dd42a49, Data2: 0x5329, Data3: 0x4832,
	Data4: [8]byte{0x8d, 0xfd, 0x43, 0xd9, 0x79, 0x15, 0x3a, 0x88},
}

const (
	eventTraceRealTimeMode   = 0x00000100
	processTraceModeRealTime = 0x00000100
	// PROCESS_TRACE_MODE_EVENT_RECORD = 0x10000000（evntcons.h）。
	// 写成 0x1000 会变成 PROCESS_TRACE_MODE_RAW_TIMESTAMP，
	// ETW 将按「经典 EVENT_TRACE」回调，EventRecordCallback 读到的是错位字段。
	processTraceModeEvent = 0x10000000

	eventControlCodeEnable = 1
	// 关键字用全 1：manifest 里事件同时带 Analytic 通道位（0x8000000000000000）
	// 与 IPv4/IPv6 位（0x10/0x20），全开才能确保该提供程序的收发事件都启用，
	// 也不用猜测 MatchAnyKeyword=0 在不同版本上的含义。
	kernelNetworkAllKeywords = ^uint64(0)
	// 只定义了 win:Informational(4)；用 Verbose(5) 覆盖全部级别，避免版本差异。
	traceLevelVerbose = 5

	eventTraceControlStop = 1

	wnodeFlagTracedGuid = 0x00020000
	errorAlreadyExists  = 183

	// 实时会话每秒把缓冲区交给消费者；这正是「网速稳定」的关键。
	eventTraceFlushSeconds = 1
	// 会话异常退出（ProcessTrace 返回）后的重试间隔。旧实现是 60 秒，
	// 一次抖动就让列空白一分钟。
	netSessionRetry = 10 * time.Second
	// 实时会话不会随创建它的进程退出而消失（Agent 每次自动升级都会换 PID），
	// 残留会话会继续接收所有网络事件。启动时清理掉属主进程已不在的旧会话。
	procNetSessionPrefix = "ZJPanel-ProcNet-"
)

var (
	advapi32           = windows.NewLazySystemDLL("advapi32.dll")
	procStartTrace     = advapi32.NewProc("StartTraceW")
	procControlTrace   = advapi32.NewProc("ControlTraceW")
	procEnableTraceEx2 = advapi32.NewProc("EnableTraceEx2")
	procOpenTrace      = advapi32.NewProc("OpenTraceW")
	procProcessTrace   = advapi32.NewProc("ProcessTrace")
	procCloseTrace     = advapi32.NewProc("CloseTrace")
	procQueryAllTraces = advapi32.NewProc("QueryAllTracesW")
)

// ---- 与 Windows SDK 一一对应的结构体 ----

type wnodeHeader struct {
	BufferSize        uint32
	ProviderId        uint32
	HistoricalContext uint64
	TimeStamp         uint64
	Guid              windows.GUID
	ClientContext     uint32
	Flags             uint32
}

type eventTraceProperties struct {
	Wnode               wnodeHeader
	BufferSize          uint32
	MinimumBuffers      uint32
	MaximumBuffers      uint32
	MaximumFileSize     uint32
	LogFileMode         uint32
	FlushTimer          uint32
	EnableFlags         uint32
	AgeLimit            int32
	NumberOfBuffers     uint32
	FreeBuffers         uint32
	EventsLost          uint32
	BuffersWritten      uint32
	LogBuffersLost      uint32
	RealTimeBuffersLost uint32
	LoggerThreadId      windows.Handle
	LogFileNameOffset   uint32
	LoggerNameOffset    uint32
}

type systemTime struct {
	Year, Month, DayOfWeek, Day, Hour, Minute, Second, Milliseconds uint16
}

type timeZoneInformation struct {
	Bias         int32
	StandardName [32]uint16
	StandardDate systemTime
	StandardBias int32
	DaylightName [32]uint16
	DaylightDate systemTime
	DaylightBias int32
}

// traceLogfileHeader 对应 TRACE_LOGFILE_HEADER（sizeof = 280）。
//
// 注意：StartBuffers/PointerSize/EventsLost/CpuSpeedInMHz 是 LogInstanceGuid 的
// **联合体**字段，不能单独追加在 GUID 后面；多写这四个字段会把后续 LoggerName/
// LogFileName/时间等全部推后，最终使 EVENT_TRACE_LOGFILEW 里的 EventRecordCallback
// 整体偏 24 字节——ETW 在真实偏移上读到的是 NULL，于是会话活着、回调永不触发
// （进程网速恒为 0 的真正根因）。
type traceLogfileHeader struct {
	BufferSize         uint32
	Version            uint32
	ProviderVersion    uint32
	NumberOfProcessors uint32
	EndTime            int64
	TimerResolution    uint32
	MaximumFileSize    uint32
	LogFileMode        uint32
	BuffersWritten     uint32
	LogInstanceGuid    windows.GUID // 与 {StartBuffers, PointerSize, EventsLost, CpuSpeedInMHz} 共用
	LoggerName         uintptr
	LogFileName        uintptr
	TimeZone           timeZoneInformation
	BootTime           int64
	PerfFreq           int64
	StartTime          int64
	ReservedFlags      uint32
	BuffersLost        uint32
}

// eventTraceHeader 对应 EVENT_TRACE_HEADER（sizeof = 48）。
type eventTraceHeader struct {
	Size           uint16
	FieldTypeFlags uint16
	Version        uint32
	ThreadId       uint32
	ProcessId      uint32
	TimeStamp      int64
	Guid           windows.GUID
	KernelTime     uint32
	UserTime       uint32
}

// eventTrace 对应 EVENT_TRACE（sizeof = 88）。
type eventTrace struct {
	Header           eventTraceHeader
	InstanceId       uint32
	ParentInstanceId uint32
	ParentGuid       windows.GUID
	MofData          uintptr
	MofLength        uint32
	ClientContext    uint32
}

// eventTraceLogfile 对应 EVENT_TRACE_LOGFILEW（sizeof = 448）。
type eventTraceLogfile struct {
	LogFileName         *uint16
	LoggerName          *uint16
	CurrentTime         int64
	BuffersRead         uint32
	ProcessTraceMode    uint32
	CurrentEvent        eventTrace
	LogfileHeader       traceLogfileHeader
	BufferCallback      uintptr
	BufferSize          uint32
	Filled              uint32
	EventsLost          uint32
	_                   uint32
	EventRecordCallback uintptr
	IsKernelTrace       uint32
	_                   uint32
	Context             unsafe.Pointer
}

// eventHeader 对应 EVENT_HEADER（sizeof = 80）。
type eventHeader struct {
	Size          uint16
	HeaderType    uint16
	Flags         uint16
	EventProperty uint16
	ThreadId      uint32
	ProcessId     uint32
	TimeStamp     int64
	ProviderId    windows.GUID
	Id            uint16
	Version       uint8
	Channel       uint8
	Level         uint8
	Opcode        uint8
	Task          uint16
	Keyword       uint64
	KernelTime    uint32
	UserTime      uint32
	ActivityId    windows.GUID
}

type etwBufferContext struct {
	ProcessorIndex uint16
	LoggerId       uint16
}

// eventRecord 对应 EVENT_RECORD（sizeof = 112）。
type eventRecord struct {
	EventHeader       eventHeader
	BufferContext     etwBufferContext
	ExtendedDataCount uint16
	UserDataLength    uint16
	ExtendedData      uintptr
	UserData          uintptr
	UserContext       uintptr
}

// ---- 采样器 ----

type windowsNetSampler struct {
	mu      sync.Mutex
	acc     map[int32]netCounter
	lastTry time.Time
	logged  map[string]bool // 每类失败只记一次日志
	logMu   sync.Mutex      // logged 会被消费线程与采样线程同时访问
	seen    bool            // 已收到过事件（只用来记一条诊断日志）
	cleaned bool            // 已清理过残留会话
	// callbacks 是 ETW 回调实际被调用的次数（诊断：区分「没投递」与「投递了但被过滤」）。
	callbacks atomic.Uint64

	sessionName    string
	sessionNamePtr *uint16
	session        windows.Handle
	trace          uint64
	props          []byte
	// logfile 必须持有：OpenTraceW 保存的是它的指针（见文件头说明）。
	logfile *eventTraceLogfile
	// callback 只注册一次：syscall.NewCallback 每次调用都会分配新的回调桩，
	// 会话重建时复用同一个。
	callback uintptr
}

func newNetSampler() netSampler {
	s := &windowsNetSampler{acc: map[int32]netCounter{}, logged: map[string]bool{}}
	s.sessionName = procNetSessionPrefix + strconv.Itoa(os.Getpid())
	s.sessionNamePtr, _ = windows.UTF16PtrFromString(s.sessionName)
	s.callback = syscall.NewCallback(s.onEvent)
	// 懒启动：真正开始看进程列表时才建实时会话（Sample 里的 lastTry 判断），
	// 没人看进程时不为 ETW 支付任何开销。
	return s
}

func (s *windowsNetSampler) Close() {
	s.mu.Lock()
	namePtr, session, props, running := s.sessionNamePtr, s.session, s.props, s.trace != 0
	s.mu.Unlock()
	if !running {
		return
	}
	// 停会话会让阻塞中的 ProcessTrace 返回，随后由消费线程关句柄、停会话。
	if session != 0 && len(props) > 0 {
		_, _, _ = procControlTrace.Call(uintptr(session), uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
	}
}

func (s *windowsNetSampler) Sample(pids []int32) (map[int32]netCounter, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.trace == 0 && time.Since(s.lastTry) >= netSessionRetry {
		s.lastTry = time.Now()
		s.startLocked()
	}
	if s.trace == 0 {
		return nil, false
	}
	out := make(map[int32]netCounter, len(pids))
	keep := make(map[int32]netCounter, len(s.acc))
	for _, pid := range pids {
		c := s.acc[pid]
		out[pid] = c
		keep[pid] = c
	}
	s.acc = keep // 丢弃已退出进程，避免 PID 复用继承旧计数
	return out, true
}

// startLocked 建会话；失败记录原因并静默（前端按 netSupported=false 隐藏列）。
func (s *windowsNetSampler) startLocked() {
	s.stopStaleSessionsLocked()
	props := s.buildProps()
	var session windows.Handle
	ret, _, _ := procStartTrace.Call(uintptr(unsafe.Pointer(&session)), uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])))
	if ret == errorAlreadyExists {
		// 上次进程异常退出留下的同名会话：先停掉再重试一次。
		_, _, _ = procControlTrace.Call(0, uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
		props = s.buildProps()
		ret, _, _ = procStartTrace.Call(uintptr(unsafe.Pointer(&session)), uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])))
	}
	if ret != 0 {
		s.logOnce("StartTraceW", uint32(ret))
		return
	}
	guid := kernelNetworkProviderID
	ret, _, _ = procEnableTraceEx2.Call(uintptr(session), uintptr(unsafe.Pointer(&guid)), eventControlCodeEnable, traceLevelVerbose, uintptr(kernelNetworkAllKeywords), 0, 0, 0)
	if ret != 0 {
		s.logOnce("EnableTraceEx2", uint32(ret))
		_, _, _ = procControlTrace.Call(uintptr(session), uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
		return
	}

	logfile := &eventTraceLogfile{
		LoggerName:          s.sessionNamePtr,
		ProcessTraceMode:    processTraceModeRealTime | processTraceModeEvent,
		EventRecordCallback: s.callback,
	}
	trace, _, _ := procOpenTrace.Call(uintptr(unsafe.Pointer(logfile)))
	if trace == 0 || trace == ^uintptr(0) {
		s.logOnce("OpenTraceW", 0)
		_, _, _ = procControlTrace.Call(uintptr(session), uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
		return
	}

	s.session = session
	s.trace = uint64(trace)
	s.props = props
	s.logfile = logfile
	go s.consume(uint64(trace), session, props)
}

// consume 在固定 OS 线程上阻塞消费事件，直到会话停止/出错。
//
// ProcessTrace 是长时间阻塞的原生调用，事件回调也在同一个线程上进入 Go；
// LockOSThread 把消费固定在一个 OS 线程上，与其它 ETW 消费者的做法一致。
func (s *windowsNetSampler) consume(trace uint64, session windows.Handle, props []byte) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer func() {
		_ = recover()
		// 会话比 trace 句柄活得久：先停会话（已停过则忽略错误），再关句柄，
		// 避免异常路径上留下没人消费的实时会话。
		if len(props) > 0 {
			_, _, _ = procControlTrace.Call(uintptr(session), uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
		}
		_, _, _ = procCloseTrace.Call(uintptr(trace))
		s.mu.Lock()
		if s.trace == trace {
			s.trace, s.session = 0, 0
		}
		s.mu.Unlock()
	}()
	handle := trace
	ret, _, _ := procProcessTrace.Call(uintptr(unsafe.Pointer(&handle)), 1, 0, 0)
	if ret != 0 && ret != ^uintptr(0) {
		// 消费线程意外返回：记一次原因，Sample 会在 netSessionRetry 后重建会话。
		s.logOnce("ProcessTrace", uint32(ret))
	}
}

// onEvent 是 ETW 事件回调（由系统在消费线程上调用）。
//
// 不按 EVENT_HEADER.ProviderId 过滤：StartTrace/EnableTraceEx2 只启用
// Microsoft-Windows-Kernel-Network，别的提供程序的事件不会进来；而清单事件与经典
// 投递路径的头部 GUID 写法未必一致，硬过滤反而可能把该统计的事件全部丢掉。
// 事件号 + 正文长度校验已经足够收窄。
//
// ptr 是 C 传入的地址：直接 unsafe.Pointer(ptr) 会触发 go vet 的 unsafeptr
// 检查，改用 ptrFromUintptr（语义等价，仅中转内存表示）。
func ptrFromUintptr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

func (s *windowsNetSampler) onEvent(ptr uintptr) uintptr {
	s.callbacks.Add(1)
	if ptr == 0 {
		return 0
	}
	rec := (*eventRecord)(ptrFromUintptr(ptr))
	if rec.UserData == 0 {
		return 0
	}
	out, ok := netEventDirection(rec.EventHeader.Id)
	if !ok {
		return 0
	}
	ud := unsafe.Slice((*byte)(ptrFromUintptr(rec.UserData)), int(rec.UserDataLength))
	pid, size, ok := parseNetEventPayload(ud)
	if !ok {
		return 0
	}
	s.mu.Lock()
	c := s.acc[pid]
	if out {
		c.out += size
	} else {
		c.in += size
	}
	s.acc[pid] = c
	if !s.seen {
		s.seen = true
		// 一条诊断：证明整条链路（会话→投递→解析）通了，也顺手记录实际提供程序 GUID，
		// 后面再遇到「值恒 0」时能据此判断是会话没数据还是解析对不上。
		slog.Info("process net sampler receiving events", "provider", rec.EventHeader.ProviderId.String(), "eventId", rec.EventHeader.Id)
	}
	s.mu.Unlock()
	return 0
}

// stopStaleSessionsLocked 停掉「创建它的进程已经不在」的同系列残留会话。
//
// 实时 ETW 会话不随进程退出而结束；Agent 每次自动升级都会换 PID，旧会话会继续
// 接收全系统的网络事件（每个事件都要往每个会话写一份），长期下来是一笔纯浪费。
// 这里只清理属主进程已不存在的同名会话，不会影响同时运行的另一个面板/Agent
// （它们以不同 PID 命名，进程仍存活）。枚举失败（无权限等）直接跳过。
func (s *windowsNetSampler) stopStaleSessionsLocked() {
	if s.cleaned {
		return
	}
	s.cleaned = true
	const (
		maxSessions = 128
		nameRoom    = 512 // 会话名最长 1024 字节，留够
	)
	bufSize := int(unsafe.Sizeof(eventTraceProperties{})) + nameRoom
	bufs := make([][]byte, maxSessions)
	ptrs := make([]uintptr, maxSessions)
	for i := range bufs {
		b := make([]byte, bufSize)
		(*eventTraceProperties)(unsafe.Pointer(&b[0])).Wnode.BufferSize = uint32(bufSize)
		bufs[i] = b
		ptrs[i] = uintptr(unsafe.Pointer(&b[0]))
	}
	var count uint32
	ret, _, _ := procQueryAllTraces.Call(uintptr(unsafe.Pointer(&ptrs[0])), uintptr(maxSessions), uintptr(unsafe.Pointer(&count)))
	if ret != 0 {
		return
	}
	for i := 0; i < int(count) && i < len(bufs); i++ {
		b := bufs[i]
		p := (*eventTraceProperties)(unsafe.Pointer(&b[0]))
		off := int(p.LoggerNameOffset)
		if off <= 0 || off >= len(b)-1 {
			continue
		}
		name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&b[off])), (len(b)-off)/2))
		suffix, ok := strings.CutPrefix(name, procNetSessionPrefix)
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(suffix)
		if err != nil || pid <= 0 || pid == os.Getpid() || processAlive(uint32(pid)) {
			continue
		}
		_, _, _ = procControlTrace.Call(0, uintptr(unsafe.Pointer(&b[off])), uintptr(unsafe.Pointer(&b[0])), eventTraceControlStop)
	}
}

// processAlive 判断 PID 是否仍存在（存在即不碰它的会话）。
func processAlive(pid uint32) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}

// buildProps 构造 EVENT_TRACE_PROPERTIES + 会话名。
func (s *windowsNetSampler) buildProps() []byte {
	var props eventTraceProperties
	size := int(unsafe.Sizeof(props)) + 2*(len(s.sessionName)+1)
	buf := make([]byte, size)
	p := (*eventTraceProperties)(unsafe.Pointer(&buf[0]))
	p.Wnode.BufferSize = uint32(size)
	p.Wnode.Flags = wnodeFlagTracedGuid
	p.LogFileMode = eventTraceRealTimeMode
	p.FlushTimer = eventTraceFlushSeconds
	p.LoggerNameOffset = uint32(unsafe.Sizeof(props))
	name := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[p.LoggerNameOffset])), len(s.sessionName)+1)
	copy(name, syscall.StringToUTF16(s.sessionName))
	return buf
}

func (s *windowsNetSampler) logOnce(api string, code uint32) {
	s.logMu.Lock()
	if s.logged[api] {
		s.logMu.Unlock()
		return
	}
	s.logged[api] = true
	s.logMu.Unlock()
	slog.Info("process net rate unavailable on Windows", "api", api, "code", code,
		"hint", "run the panel as Administrator, or view the host through its Agent (service runs as LocalSystem)")
}
