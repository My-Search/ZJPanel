package meshtun

import (
	"bytes"
	"context"
	"net/netip"
	"testing"
)

// buildIPv4 造一个最小 IPv4 包（20 字节头 + payload），只填解析用得到的字段。
func buildIPv4(src, dst netip.Addr, payload []byte) []byte {
	pkt := make([]byte, ipv4HeaderLen+len(payload))
	pkt[0] = 0x45 // version 4, IHL 5
	copy(pkt[12:16], src.AsSlice())
	copy(pkt[16:20], dst.AsSlice())
	copy(pkt[ipv4HeaderLen:], payload)
	return pkt
}

func TestIPv4Dst(t *testing.T) {
	src := netip.MustParseAddr("10.10.0.2")
	dst := netip.MustParseAddr("10.10.0.3")
	pkt := buildIPv4(src, dst, []byte("hello"))

	got, err := IPv4Dst(pkt)
	if err != nil {
		t.Fatalf("IPv4Dst: %v", err)
	}
	if got != dst {
		t.Errorf("dst = %v, want %v", got, dst)
	}

	gotSrc, err := IPv4Src(pkt)
	if err != nil {
		t.Fatalf("IPv4Src: %v", err)
	}
	if gotSrc != src {
		t.Errorf("src = %v, want %v", gotSrc, src)
	}
}

func TestIPv4DstRejectsBadPackets(t *testing.T) {
	cases := []struct {
		name string
		pkt  []byte
	}{
		{"空包", nil},
		{"短于头长", make([]byte, 10)},
		{"IPv6 包", append([]byte{0x60}, make([]byte, 39)...)},
		{"IHL 非法", append([]byte{0x44}, make([]byte, 19)...)}, // IHL=4 < 5
	}
	for _, c := range cases {
		if _, err := IPv4Dst(c.pkt); err == nil {
			t.Errorf("%s: 应当报错", c.name)
		}
	}
}

// fakeLookup 内存版准入与路由反查。
type fakeLookup struct {
	authorized map[uint]netip.Addr
	byIP       map[netip.Addr]uint
}

func (f fakeLookup) AuthorizeTunnel(hostID uint) (netip.Addr, error) {
	addr, ok := f.authorized[hostID]
	if !ok {
		return netip.Addr{}, ErrNotAuthorized
	}
	return addr, nil
}

func (f fakeLookup) ResolveMeshIP(addr netip.Addr) uint { return f.byIP[addr] }

// 路由表：把包投递给目的主机，目标不存在时计数丢弃。
func TestRouteDropsUnknownTarget(t *testing.T) {
	a := netip.MustParseAddr("10.10.0.2")
	lookup := fakeLookup{
		authorized: map[uint]netip.Addr{1: a},
		byIP:       map[netip.Addr]uint{a: 1},
	}
	svc := New(lookup)

	// 源主机自己发给自己：应当丢弃（不能回环给自己的隧道）。
	from := &tunnelConn{hostID: 1, meshIP: a, up: true}
	pkt := buildIPv4(a, a, []byte("self"))
	svc.route(pkt, from)
	if st := from.snapshot(); st.Drops != 1 {
		t.Errorf("自发自收应丢 1 个包，实际 %d", st.Drops)
	}

	// 目的地址不在组网里：丢弃。
	unknown := buildIPv4(a, netip.MustParseAddr("10.10.0.99"), []byte("x"))
	svc.route(unknown, from)
	if st := from.snapshot(); st.Drops != 2 {
		t.Errorf("未知目标应累计丢弃 2 个包，实际 %d", st.Drops)
	}

	// 非法包：丢弃。
	svc.route([]byte{0x60, 0, 0}, from)
	if st := from.snapshot(); st.Drops != 3 {
		t.Errorf("非法包应累计丢弃 3 个包，实际 %d", st.Drops)
	}
}

// 源地址必须等于发送主机的组网地址；合法包只入队，不在读循环里同步写目标。
func TestRouteValidatesSourceAndQueues(t *testing.T) {
	a := netip.MustParseAddr("10.10.0.2")
	b := netip.MustParseAddr("10.10.0.3")
	lookup := fakeLookup{
		authorized: map[uint]netip.Addr{1: a, 2: b},
		byIP:       map[netip.Addr]uint{a: 1, b: 2},
	}
	svc := New(lookup)
	to := &tunnelConn{
		hostID: 2, meshIP: b, up: true,
		ctx: context.Background(), send: make(chan []byte, 1),
	}
	svc.tunnels[2] = to
	from := &tunnelConn{hostID: 1, meshIP: a, up: true}

	pkt := buildIPv4(a, b, []byte("ok"))
	svc.route(pkt, from)
	select {
	case got := <-to.send:
		if !bytes.Equal(got, pkt) {
			t.Errorf("入队包被改写: got %x, want %x", got, pkt)
		}
	default:
		t.Fatal("合法包应进入目标发送队列")
	}
	if st := from.snapshot(); st.Drops != 0 {
		t.Errorf("合法包不应丢弃，实际 drops=%d", st.Drops)
	}

	// 源地址不属于发送主机：必须在目的查找之前丢弃。
	spoof := buildIPv4(netip.MustParseAddr("10.10.0.99"), b, []byte("spoof"))
	svc.route(spoof, from)
	if st := from.snapshot(); st.Drops != 1 {
		t.Errorf("伪造源地址应丢弃 1 个包，实际 %d", st.Drops)
	}

	// 目标队列满：丢包并计数，不能阻塞源主机的读循环。
	to.send = make(chan []byte) // 无缓冲且无接收者
	svc.route(pkt, from)
	if st := from.snapshot(); st.Drops != 2 {
		t.Errorf("队列满应丢弃并计数，实际 %d", st.Drops)
	}
}

func TestIPv4Checksum(t *testing.T) {
	// RFC 1071 示例头（含正确校验和 0xb1e6）：
	// 对整个头（含校验和字段）再算一次必须为 0，这是校验和的自洽性。
	hdr := []byte{
		0x45, 0x00, 0x00, 0x3c, 0x1c, 0x46, 0x40, 0x00, 0x40, 0x06,
		0xb1, 0xe6, 0xac, 0x10, 0x0a, 0x63, 0xac, 0x10, 0x0a, 0x0c,
	}
	if got := IPv4Checksum(hdr); got != 0 {
		t.Errorf("含校验和的整头再算应为 0，实际 %#x", got)
	}
	// 校验和字段清零后应算出 0xb1e6（构建回包时的用法）。
	zeroed := append([]byte(nil), hdr...)
	zeroed[10], zeroed[11] = 0, 0
	if got := IPv4Checksum(zeroed); got != 0xb1e6 {
		t.Errorf("清零后应算出 0xb1e6，实际 %#x", got)
	}
}
