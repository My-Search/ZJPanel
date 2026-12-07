package boot

import (
	"context"
	"fmt"
	"net"

	"zjpanel/backend/internal/portforward"
	"zjpanel/backend/internal/relay"
)

// localRelayDialer 面板本机作为**入口**时的跨主机拨号器。
//
// 本机监听端口后，跨主机规则的上游不在本地直连（目标 10.10.0.x 在宿主机上不可达），
// 而是由面板中继服务代为连接目标主机 Agent。本机规则（Relay == nil）仍走直连。
type localRelayDialer struct {
	direct portforward.DirectDialer
	svc    *relay.Service
	// localHostID 本机伪主机 ID（用于中继准入，校验规则确实挂在本机名下）。
	localHostID uint
}

func (d localRelayDialer) DialTCP(ctx context.Context, spec portforward.Spec) (net.Conn, error) {
	if spec.Relay == nil {
		return d.direct.DialTCP(ctx, spec)
	}
	if d.svc == nil {
		return nil, fmt.Errorf("中继服务未装配")
	}
	conn, _, err := d.svc.DialTarget(ctx, d.localHostID, spec.ID, relay.RelaySpec{
		DstHostID: spec.Relay.HostID, DstAddr: spec.Relay.DstAddr, DstPort: spec.Relay.DstPort, Proto: "tcp",
	})
	return conn, err
}

func (d localRelayDialer) ListenUDP(ctx context.Context, spec portforward.Spec) (net.PacketConn, error) {
	if spec.Relay == nil {
		return d.direct.ListenUDP(ctx, spec)
	}
	if d.svc == nil {
		return nil, fmt.Errorf("中继服务未装配")
	}
	_, pc, err := d.svc.DialTarget(ctx, d.localHostID, spec.ID, relay.RelaySpec{
		DstHostID: spec.Relay.HostID, DstAddr: spec.Relay.DstAddr, DstPort: spec.Relay.DstPort, Proto: "udp",
	})
	return pc, err
}
