//go:build windows && (amd64 || arm64)

package procstat

import (
	"encoding/binary"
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
		{"traceLogfileHeader", unsafe.Sizeof(traceLogfileHeader{}), 304},
		{"eventTraceHeader", unsafe.Sizeof(eventTraceHeader{}), 48},
		{"eventTrace", unsafe.Sizeof(eventTrace{}), 88},
		{"eventTraceLogfile", unsafe.Sizeof(eventTraceLogfile{}), 472},
		{"eventHeader", unsafe.Sizeof(eventHeader{}), 80},
		{"eventRecord", unsafe.Sizeof(eventRecord{}), 112},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s size = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestParseNetEventPayload(t *testing.T) {
	v4 := make([]byte, 20)
	binary.LittleEndian.PutUint32(v4[0:], 4242)
	binary.LittleEndian.PutUint32(v4[4:], 1500)
	if pid, size, ok := parseNetEventPayload(v4); !ok || pid != 4242 || size != 1500 {
		t.Fatalf("IPv4 payload parsed as pid=%d size=%d ok=%v", pid, size, ok)
	}

	v6 := make([]byte, 44)
	binary.LittleEndian.PutUint32(v6[0:], 7)
	binary.LittleEndian.PutUint32(v6[4:], 64<<10)
	if pid, size, ok := parseNetEventPayload(v6); !ok || pid != 7 || size != 64<<10 {
		t.Fatalf("IPv6 payload parsed as pid=%d size=%d ok=%v", pid, size, ok)
	}

	// 事件正文比 IPv6 更长（新系统追加了字段）：前两个字段依旧是 PID/size
	long := make([]byte, 28)
	binary.LittleEndian.PutUint32(long[0:], 11)
	binary.LittleEndian.PutUint32(long[4:], 2048)
	if pid, size, ok := parseNetEventPayload(long); !ok || pid != 11 || size != 2048 {
		t.Fatalf("扩展长度 payload 解析错误: pid=%d size=%d ok=%v", pid, size, ok)
	}

	if _, _, ok := parseNetEventPayload([]byte{1, 2, 3}); ok {
		t.Fatal("其它长度的事件不应被当作网络事件")
	}
	if _, _, ok := parseNetEventPayload(nil); ok {
		t.Fatal("空 payload 不应被解析")
	}
}

func TestNetEventDirection(t *testing.T) {
	send := []uint16{10, 12, 14, 16}
	recv := []uint16{11, 13, 15, 17}
	for _, id := range send {
		if out, ok := netEventDirection(id); !ok || !out {
			t.Fatalf("event %d 应为发送方向", id)
		}
	}
	for _, id := range recv {
		if out, ok := netEventDirection(id); !ok || out {
			t.Fatalf("event %d 应为接收方向", id)
		}
	}
	if _, ok := netEventDirection(99); ok {
		t.Fatal("未知事件号不应参与统计")
	}
}
