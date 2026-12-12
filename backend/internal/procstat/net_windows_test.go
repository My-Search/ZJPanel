//go:build windows && (amd64 || arm64)

package procstat

import (
	"testing"
	"unsafe"
)

// 结构体布局必须与 Windows SDK 一致，否则 ETW 回调里的指针与长度会读错位置。
func TestETWStructSizes(t *testing.T) {
	cases := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"wnodeHeader", unsafe.Sizeof(wnodeHeader{}), 48},
		{"eventTraceProperties", unsafe.Sizeof(eventTraceProperties{}), 120},
		{"traceLogfileHeader", unsafe.Sizeof(traceLogfileHeader{}), 280},
		{"eventTraceHeader", unsafe.Sizeof(eventTraceHeader{}), 48},
		{"eventTrace", unsafe.Sizeof(eventTrace{}), 88},
		{"eventTraceLogfile", unsafe.Sizeof(eventTraceLogfile{}), 448},
		{"eventHeader", unsafe.Sizeof(eventHeader{}), 80},
		{"eventRecord", unsafe.Sizeof(eventRecord{}), 112},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s size = %d, want %d", c.name, c.got, c.want)
		}
	}
}

// 光看总大小不够：字段偏移错了照样会静默失效。EventRecordCallback 偏 24 字节时，
// ETW 在真实偏移上读到 NULL，会话正常但回调永不触发（v1.20.1 之前就是这样）。
func TestETWStructOffsets(t *testing.T) {
	logfile := eventTraceLogfile{}
	if off := unsafe.Offsetof(logfile.EventRecordCallback); off != 424 {
		t.Errorf("EventRecordCallback offset = %d, want 424", off)
	}
	if off := unsafe.Offsetof(logfile.Context); off != 440 {
		t.Errorf("Context offset = %d, want 440", off)
	}
	if off := unsafe.Offsetof(logfile.LogfileHeader); off != 120 {
		t.Errorf("LogfileHeader offset = %d, want 120", off)
	}

	header := traceLogfileHeader{}
	for _, c := range []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"LoggerName", unsafe.Offsetof(header.LoggerName), 56},
		{"LogFileName", unsafe.Offsetof(header.LogFileName), 64},
		{"TimeZone", unsafe.Offsetof(header.TimeZone), 72},
		{"BootTime", unsafe.Offsetof(header.BootTime), 248},
	} {
		if c.got != c.want {
			t.Errorf("traceLogfileHeader.%s offset = %d, want %d", c.name, c.got, c.want)
		}
	}

	rec := eventRecord{}
	if off := unsafe.Offsetof(rec.UserDataLength); off != 86 {
		t.Errorf("UserDataLength offset = %d, want 86", off)
	}
	if off := unsafe.Offsetof(rec.UserData); off != 96 {
		t.Errorf("UserData offset = %d, want 96", off)
	}
}

// FlushTimer 是「网速稳不稳定」的关键参数，退化成 0 会重新出现长时间 0 + 尖峰。
func TestETWSessionPropsFlushTimer(t *testing.T) {
	s := &windowsNetSampler{sessionName: "ZJPanel-ProcNet-test"}
	props := s.buildProps()
	p := (*eventTraceProperties)(unsafe.Pointer(&props[0]))
	if eventTraceFlushSeconds != 1 {
		t.Fatalf("eventTraceFlushSeconds = %d，实时投递需要 1 秒", eventTraceFlushSeconds)
	}
	if p.FlushTimer != 1 {
		t.Fatalf("FlushTimer = %d, want 1 秒", p.FlushTimer)
	}
	if p.LogFileMode&eventTraceRealTimeMode == 0 {
		t.Fatal("实时会话必须设置 EVENT_TRACE_REAL_TIME_MODE")
	}
	if p.LoggerNameOffset == 0 || int(p.LoggerNameOffset)+2*(len(s.sessionName)+1) != len(props) {
		t.Fatalf("LoggerNameOffset = %d 与缓冲区长度 %d 对不上", p.LoggerNameOffset, len(props))
	}
}

// EVENT_RECORD 回调模式的标志位：0x1000 是 RAW_TIMESTAMP，不是 EVENT_RECORD。
func TestETWProcessTraceModeEvent(t *testing.T) {
	if processTraceModeEvent != 0x10000000 {
		t.Fatalf("processTraceModeEvent = %#x, want 0x10000000（PROCESS_TRACE_MODE_EVENT_RECORD）", processTraceModeEvent)
	}
	if processTraceModeEvent&0x1000 != 0 {
		t.Fatal("processTraceModeEvent 不能包含 PROCESS_TRACE_MODE_RAW_TIMESTAMP(0x1000)")
	}
}
