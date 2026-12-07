package portforward

import (
	"context"
	"net"
	"net/netip"
	"time"
)

// dialTimeout 单次上游拨号超时（与改造前的 net.Dialer{Timeout: 5s} 一致）。
const dialTimeout = 5 * time.Second

// ConnDialer 抽象「一条转发的上游连接从哪里来」。
//
// 默认实现 DirectDialer 直接在本机拨号（原有行为）；跨主机转发时由
// Agent 注入中继实现：字节流经面板中转，最终由目标主机的 Agent 拨
// DstAddr:DstPort。放在这里而不是 tcp.go/udp.go 内联 net.Dial，是为了让
// 数据面逻辑对「直连 / 中继」无感。
type ConnDialer interface {
	// DialTCP 建立一条 TCP 上游连接。spec 携带本规则完整配置（含 Relay）。
	DialTCP(ctx context.Context, spec Spec) (net.Conn, error)
	// ListenUDP 建立一个可收发 UDP 数据报的上游。返回的 PacketConn 的
	// RemoteAddr 不参与业务语义，调用方只用 WriteTo/ReadFrom 收发。
	ListenUDP(ctx context.Context, spec Spec) (net.PacketConn, error)
}

// DirectDialer 本机直连：等价于改造前的 net.Dialer / net.ListenPacket。
type DirectDialer struct {
	// Resolve 在拨号前替换目标地址（Agent 用来把云元数据地址改成拒绝地址）。
	Resolve func(netip.Addr) netip.Addr
}

func (d DirectDialer) target(spec Spec) netip.AddrPort {
	addr, err := parseTargetAddr(spec.TargetAddr)
	if err != nil {
		return netip.AddrPort{}
	}
	if d.Resolve != nil {
		addr = d.Resolve(addr)
	}
	return netip.AddrPortFrom(addr, uint16(spec.TargetPort))
}

func (d DirectDialer) DialTCP(ctx context.Context, spec Spec) (net.Conn, error) {
	ap := d.target(spec)
	network := "tcp"
	if ap.Addr().Unmap().Is4() {
		network = "tcp4"
	} else if ap.IsValid() {
		network = "tcp6"
	}
	dialer := net.Dialer{Timeout: dialTimeout}
	return dialer.DialContext(ctx, network, ap.String())
}

func (d DirectDialer) ListenUDP(_ context.Context, spec Spec) (net.PacketConn, error) {
	network := "udp6"
	if d.target(spec).Addr().Unmap().Is4() {
		network = "udp4"
	}
	return net.ListenPacket(network, ":0")
}
