package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// AgentConfig Agent 连接面板中继所需的最小配置。
type AgentConfig struct {
	// RelayURL 形如 wss://panel.example.com/api/agent/relay
	RelayURL string
	// Token 主机长期 token，放 X-Agent-Token 头。
	Token string
	// DialOptions 由调用方注入（复用 Agent 既有的 TLS/CA 配置）。
	DialOptions *websocket.DialOptions
}

func (c AgentConfig) dialOptions() *websocket.DialOptions {
	opts := &websocket.DialOptions{}
	if c.DialOptions != nil {
		copied := *c.DialOptions
		opts = &copied
	}
	hdr := map[string][]string{}
	for k, v := range opts.HTTPHeader {
		hdr[k] = v
	}
	if c.Token != "" {
		hdr["X-Agent-Token"] = []string{c.Token}
	}
	opts.HTTPHeader = hdr
	return opts
}

// udpPacketConn 把一条 relay WS 适配成 net.PacketConn：一条消息 = 一个数据报。
type udpPacketConn struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool

	local net.Addr
	// onClose 关闭时回调（面板侧用它回收统计与 pending 登记）。
	onClose func()
}

func (u *udpPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		typ, data, err := u.conn.Read(u.ctx)
		if err != nil {
			return 0, nil, err
		}
		if typ != websocket.MessageBinary {
			continue
		}
		// 标准 UDP 语义：缓冲区不足时截断并丢弃剩余字节，绝不能把剩余留到
		// 下一次 Read——那会把两个独立数据报拼成一个。
		return copy(b, data), u.local, nil
	}
}

func (u *udpPacketConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	if err := u.conn.Write(u.ctx, websocket.MessageBinary, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (u *udpPacketConn) Close() error {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return nil
	}
	u.closed = true
	onClose := u.onClose
	u.mu.Unlock()
	u.cancel()
	err := u.conn.Close(websocket.StatusNormalClosure, "")
	if onClose != nil {
		onClose()
	}
	return err
}

func (u *udpPacketConn) LocalAddr() net.Addr                { return u.local }
func (u *udpPacketConn) SetDeadline(t time.Time) error      { return nil }
func (u *udpPacketConn) SetReadDeadline(t time.Time) error  { return nil }
func (u *udpPacketConn) SetWriteDeadline(t time.Time) error { return nil }

// dialRelay 建立一条到面板的中继 WS 并发送首帧 hello。
func dialRelay(ctx context.Context, cfg AgentConfig, h hello) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeWait)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, cfg.RelayURL, cfg.dialOptions())
	if err != nil {
		return nil, fmt.Errorf("连接面板中继失败: %w", err)
	}
	if err := writeJSON(ctx, conn, h); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	return conn, nil
}

// DialEntryTCP 入口侧为一条 TCP 转发建立中继连接。
// 返回的 net.Conn 读到的就是客户端发来的字节，写入即发往目标主机。
func DialEntryTCP(ctx context.Context, cfg AgentConfig, hostID, specID uint, spec RelaySpec) (net.Conn, error) {
	conn, err := dialRelay(ctx, cfg, hello{
		Role: "entry", HostID: hostID, SpecID: specID,
		DstHost: spec.DstHostID, DstAddr: spec.DstAddr, DstPort: spec.DstPort, Proto: "tcp",
	})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(maxRelayMessage)
	if err := waitReady(ctx, conn); err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "")
		return nil, err
	}
	nc := websocket.NetConn(context.Background(), conn, websocket.MessageBinary)
	// NetConn 会把底层 ReadLimit 设为 -1；恢复单条消息上限，防止对端发超长消息。
	conn.SetReadLimit(maxRelayMessage)
	return nc, nil
}

// DialEntryUDP 入口侧为一个 UDP 会话建立中继连接，返回按数据报收发的 PacketConn。
func DialEntryUDP(ctx context.Context, cfg AgentConfig, hostID, specID uint, spec RelaySpec) (net.PacketConn, error) {
	conn, err := dialRelay(ctx, cfg, hello{
		Role: "entry", HostID: hostID, SpecID: specID,
		DstHost: spec.DstHostID, DstAddr: spec.DstAddr, DstPort: spec.DstPort, Proto: "udp",
	})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(maxRelayMessage)
	if err := waitReady(ctx, conn); err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "")
		return nil, err
	}
	cctx, ccancel := context.WithCancel(context.Background())
	return &udpPacketConn{conn: conn, ctx: cctx, cancel: ccancel}, nil
}

func waitReady(ctx context.Context, conn *websocket.Conn) error {
	readCtx, cancel := context.WithTimeout(ctx, pairTimeout+handshakeWait)
	defer cancel()
	typ, data, err := conn.Read(readCtx)
	if err != nil {
		return err
	}
	if typ != websocket.MessageText {
		return fmt.Errorf("中继握手响应非法")
	}
	var rd ready
	if err := json.Unmarshal(data, &rd); err != nil {
		return fmt.Errorf("中继握手响应解析失败: %w", err)
	}
	if !rd.OK {
		if rd.Error != "" {
			return fmt.Errorf("%s", rd.Error)
		}
		return fmt.Errorf("中继配对失败")
	}
	return nil
}

// ServeTarget 目标侧：收到 relay_accept 后连回面板，把字节流接到本地目标地址。
// 该函数阻塞到流结束。
func ServeTarget(ctx context.Context, cfg AgentConfig, p AcceptParams) error {
	conn, err := dialRelay(ctx, cfg, hello{
		Role: "target", Ticket: p.Ticket, StreamID: p.StreamID,
	})
	if err != nil {
		return err
	}
	conn.SetReadLimit(maxRelayMessage)
	defer conn.Close(websocket.StatusNormalClosure, "")

	addr := net.JoinHostPort(p.DstAddr, fmt.Sprintf("%d", p.DstPort))
	if p.Proto == "udp" {
		return serveTargetUDP(ctx, conn, addr)
	}
	return serveTargetTCP(ctx, conn, addr)
}

func serveTargetTCP(ctx context.Context, conn *websocket.Conn, addr string) error {
	d := net.Dialer{Timeout: dialTimeout}
	up, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "target unreachable")
		return fmt.Errorf("拨号目标 %s 失败: %w", addr, err)
	}
	defer up.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(2)

	// WS → 目标
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			if _, err := up.Write(data); err != nil {
				return
			}
		}
	}()
	// 目标 → WS
	go func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 32*1024)
		for {
			n, err := up.Read(buf)
			if n > 0 {
				if werr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	wg.Wait()
	return nil
}

func serveTargetUDP(ctx context.Context, conn *websocket.Conn, addr string) error {
	raddr, err := netip.ParseAddrPort(addr)
	if err != nil {
		_ = conn.Close(websocket.StatusProtocolError, "")
		return fmt.Errorf("UDP 目标地址非法: %s", addr)
	}
	up, err := net.ListenUDP("udp", nil)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return err
	}
	defer up.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		defer cancel()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			if _, err := up.WriteToUDPAddrPort(data, raddr); err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 65535)
		for {
			n, _, err := up.ReadFromUDPAddrPort(buf)
			if n > 0 {
				if werr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	wg.Wait()
	return nil
}
