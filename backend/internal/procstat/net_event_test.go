package procstat

import (
	"encoding/binary"
	"testing"
)

// 事件号来自 Microsoft-Windows-Kernel-Network 的 manifest：只有下面 8 个事件
// 带传输字节数，其它（connect/disconnect/retransmit/accept/fail…）一律不计。
func TestNetEventDirection(t *testing.T) {
	cases := []struct {
		id  uint16
		out bool
		ok  bool
	}{
		{10, true, true},  // TCP IPv4 发送
		{11, false, true}, // TCP IPv4 接收
		{26, true, true},  // TCP IPv6 发送
		{27, false, true}, // TCP IPv6 接收
		{42, true, true},  // UDP IPv4 发送
		{43, false, true}, // UDP IPv4 接收
		{58, true, true},  // UDP IPv6 发送
		{59, false, true}, // UDP IPv6 接收
	}
	for _, c := range cases {
		out, ok := netEventDirection(c.id)
		if ok != c.ok || (ok && out != c.out) {
			t.Errorf("event %d => out=%v ok=%v, want out=%v ok=%v", c.id, out, ok, c.out, c.ok)
		}
	}

	// 这些事件号在 v1.20.1 之前被误当收发（12/13 当成 IPv6 TCP、14/16 当成 UDP），
	// 会把地址字段当字节数。必须全部忽略。
	ignored := []uint16{0, 12, 13, 14, 15, 16, 17, 18, 28, 29, 30, 31, 32, 34, 49, 99}
	for _, id := range ignored {
		if out, ok := netEventDirection(id); ok {
			t.Errorf("event %d 不应参与字节统计（被当成 out=%v）", id, out)
		}
	}
}

func TestParseNetEventPayload(t *testing.T) {
	v4 := make([]byte, 36)
	binary.LittleEndian.PutUint32(v4[0:], 4242)
	binary.LittleEndian.PutUint32(v4[4:], 1500)
	if pid, size, ok := parseNetEventPayload(v4); !ok || pid != 4242 || size != 1500 {
		t.Fatalf("IPv4 payload parsed as pid=%d size=%d ok=%v", pid, size, ok)
	}

	v6 := make([]byte, 60)
	binary.LittleEndian.PutUint32(v6[0:], 7)
	binary.LittleEndian.PutUint32(v6[4:], 64<<10)
	if pid, size, ok := parseNetEventPayload(v6); !ok || pid != 7 || size != 64<<10 {
		t.Fatalf("IPv6 payload parsed as pid=%d size=%d ok=%v", pid, size, ok)
	}

	// 正文比已知格式更长（新系统追加了字段）：前两个字段依旧是 PID/size。
	long := make([]byte, 96)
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

	// PID 0（内核自身）与 0 字节事件没有归属/统计意义。
	zeroPid := make([]byte, 36)
	binary.LittleEndian.PutUint32(zeroPid[4:], 100)
	if _, _, ok := parseNetEventPayload(zeroPid); ok {
		t.Fatal("PID 0 不应计入")
	}
	zeroSize := make([]byte, 36)
	binary.LittleEndian.PutUint32(zeroSize[0:], 100)
	if _, _, ok := parseNetEventPayload(zeroSize); ok {
		t.Fatal("0 字节事件不应计入")
	}

	// 事件号映射错时这里可能读到地址（十亿级）：超上限直接丢弃，绝不显示天文数字。
	huge := make([]byte, 36)
	binary.LittleEndian.PutUint32(huge[0:], 100)
	binary.LittleEndian.PutUint32(huge[4:], 0x7fffffff)
	if _, _, ok := parseNetEventPayload(huge); ok {
		t.Fatal("超过单条事件上限的字节数不应计入")
	}
}
