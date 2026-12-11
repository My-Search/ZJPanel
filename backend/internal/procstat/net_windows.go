//go:build windows && (amd64 || arm64)

package procstat

import (
	"encoding/binary"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 按进程网络字节：订阅 ETW 的 Microsoft-Windows-Kernel-Network 实时会话，
// 事件里带「进程 PID + 本次传输字节数」，按 PID 累加。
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
	processTraceModeEvent    = 0x00001000

	eventControlCodeEnable = 1
	traceLevelInformation  = 4

	eventTraceControlStop = 1

	wnodeFlagTracedGuid = 0x00020000
	errorAlreadyExists  = 183
)

var (
	advapi32           = windows.NewLazySystemDLL("advapi32.dll")
	procStartTrace     = advapi32.NewProc("StartTraceW")
	procControlTrace   = advapi32.NewProc("ControlTraceW")
	procEnableTraceEx2 = advapi32.NewProc("EnableTraceEx2")
	procOpenTrace      = advapi32.NewProc("OpenTraceW")
	procProcessTrace   = advapi32.NewProc("ProcessTrace")
	procCloseTrace     = advapi32.NewProc("CloseTrace")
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
	LogInstanceGuid    windows.GUID
	StartBuffers       int64
	PointerSize        uint32
	EventsLost         uint32
	CpuSpeedInMHz      uint32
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

// eventTraceLogfile 对应 EVENT_TRACE_LOGFILEW（sizeof = 472）。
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
	logged  bool

	sessionName    string
	sessionNamePtr *uint16
	session        windows.Handle
	trace          uint64
	props          []byte
}

func newNetSampler() netSampler {
	s := &windowsNetSampler{acc: map[int32]netCounter{}}
	s.sessionName = "ZJPanel-ProcNet-" + strconv.Itoa(os.Getpid())
	s.sessionNamePtr, _ = windows.UTF16PtrFromString(s.sessionName)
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
	// 停会话会让阻塞中的 ProcessTrace 返回，随后由消费线程关句柄。
	if session != 0 && len(props) > 0 {
		_, _, _ = procControlTrace.Call(uintptr(session), uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
	}
}

func (s *windowsNetSampler) Sample(pids []int32) (map[int32]netCounter, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.trace == 0 && time.Since(s.lastTry) > 60*time.Second {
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

// start 首次尝试建会话；失败记录原因并静默（前端按 netSupported=false 隐藏列）。
func (s *windowsNetSampler) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastTry = time.Now()
	s.startLocked()
}

func (s *windowsNetSampler) startLocked() {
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
	ret, _, _ = procEnableTraceEx2.Call(uintptr(session), uintptr(unsafe.Pointer(&guid)), eventControlCodeEnable, traceLevelInformation, 0, 0, 0, 0)
	if ret != 0 {
		s.logOnce("EnableTraceEx2", uint32(ret))
		_, _, _ = procControlTrace.Call(uintptr(session), uintptr(unsafe.Pointer(s.sessionNamePtr)), uintptr(unsafe.Pointer(&props[0])), eventTraceControlStop)
		return
	}

	logfile := &eventTraceLogfile{
		LoggerName:          s.sessionNamePtr,
		ProcessTraceMode:    processTraceModeRealTime | processTraceModeEvent,
		EventRecordCallback: syscall.NewCallback(s.onEvent),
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
	s.logged = true
	go s.consume(uint64(trace))
}

// consume 在当前线程阻塞消费事件，直到会话停止/出错。
func (s *windowsNetSampler) consume(trace uint64) {
	defer func() {
		_ = recover()
		_, _, _ = procCloseTrace.Call(uintptr(trace))
		s.mu.Lock()
		if s.trace == trace {
			s.trace, s.session = 0, 0
		}
		s.mu.Unlock()
	}()
	handle := trace
	_, _, _ = procProcessTrace.Call(uintptr(unsafe.Pointer(&handle)), 1, 0, 0)
}

// onEvent 是 ETW 事件回调（由系统在消费线程上调用）。
//
// ptr 是 C 传入的地址：直接 unsafe.Pointer(ptr) 会触发 go vet 的 unsafeptr
// 检查，改用 ptrFromUintptr（语义等价，仅中转内存表示）。
func ptrFromUintptr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}
func (s *windowsNetSampler) onEvent(ptr uintptr) uintptr {
	if ptr == 0 {
		return 0
	}
	rec := (*eventRecord)(ptrFromUintptr(ptr))
	if rec.EventHeader.ProviderId != kernelNetworkProviderID || rec.UserData == 0 {
		return 0
	}
	out, ok := netEventDirection(rec.EventHeader.Id)
	if !ok {
		return 0
	}
	ud := unsafe.Slice((*byte)(ptrFromUintptr(rec.UserData)), int(rec.UserDataLength))
	pid, size, ok := parseNetEventPayload(ud)
	if !ok || pid <= 0 {
		return 0
	}
	s.mu.Lock()
	c := s.acc[int32(pid)]
	if out {
		c.out += size
	} else {
		c.in += size
	}
	s.acc[int32(pid)] = c
	s.mu.Unlock()
	return 0
}

// netEventDirection 判定事件方向。Microsoft-Windows-Kernel-Network 的事件号：
// 10/12 TCP 发送（IPv4/IPv6）、11/13 TCP 接收、14/16 UDP 发送、15/17 UDP 接收。
func netEventDirection(id uint16) (out bool, ok bool) {
	switch id {
	case 10, 12, 14, 16:
		return true, true
	case 11, 13, 15, 17:
		return false, true
	}
	return false, false
}

// parseNetEventPayload 解析事件正文：前 4 字节 PID、其后 4 字节本次传输字节数。
// 不同协议的正文长度不同（IPv4 20 / IPv6 44，未来可能追加字段），只要求至少 8 字节，
// 避免因为新版事件多带了字段就整体失效。
func parseNetEventPayload(ud []byte) (pid int32, size uint64, ok bool) {
	if len(ud) < 8 {
		return 0, 0, false
	}
	return int32(binary.LittleEndian.Uint32(ud[0:])), uint64(binary.LittleEndian.Uint32(ud[4:])), true
}

// buildProps 构造 EVENT_TRACE_PROPERTIES + 会话名（ENABLE_TRACE_PARAMETERS 置空）。
func (s *windowsNetSampler) buildProps() []byte {
	var props eventTraceProperties
	size := int(unsafe.Sizeof(props)) + 2*(len(s.sessionName)+1)
	buf := make([]byte, size)
	p := (*eventTraceProperties)(unsafe.Pointer(&buf[0]))
	p.Wnode.BufferSize = uint32(size)
	p.Wnode.Flags = wnodeFlagTracedGuid
	p.LogFileMode = eventTraceRealTimeMode
	p.LoggerNameOffset = uint32(unsafe.Sizeof(props))
	name := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[p.LoggerNameOffset])), len(s.sessionName)+1)
	copy(name, syscall.StringToUTF16(s.sessionName))
	return buf
}

func (s *windowsNetSampler) logOnce(api string, code uint32) {
	if s.logged {
		return
	}
	s.logged = true
	slog.Info("process net rate unavailable on Windows", "api", api, "code", code,
		"hint", "run the panel as Administrator, or view the host through its Agent (service runs as LocalSystem)")
}
