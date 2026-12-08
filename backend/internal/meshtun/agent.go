package meshtun

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"zjpanel/backend/internal/tun"
)

// AgentConfig Agent 侧隧道参数。
type AgentConfig struct {
	// RelayURL 面板隧道端点（如 wss://panel.example.com/api/agent/relay）。
	RelayURL string
	// Token 主机长期 token，放在 X-Agent-Token 头里鉴权。
	Token string
	// MeshIP 本机在组网里的地址（10.10.0.2）。
	MeshIP netip.Addr
	// MTU 链路 MTU，0 用默认值。
	MTU int
	// DialOptions 自定义拨号（注入 token 头、TLS 配置）。
	DialOptions *websocket.DialOptions
	// OnUp 隧道连通后回调一次，参数是实际网卡名（Linux zj0 / Windows ZJPanel / macOS utunN）。
	// 由 Agent 侧用来上报 up 状态；面板侧不需要，留空即可。
	OnUp func(iface string)
	// OnStats 隧道运行期定期回调累计收发字节，断开时再回调一次最终值。
	// 面板侧只在连接存活时能统计流量，断开后靠这份累计值展示历史用量。
	OnStats func(rx, tx uint64)
}

// AgentTunnel 一台主机上的隧道：TUN 设备 + 到面板的 WSS。
type AgentTunnel struct {
	cfg  AgentConfig
	dev  tun.Device
	conn *websocket.Conn
	nc   net.Conn // websocket.NetConn：仅用于写，提供写超时，避免每包建 context

	// rx/tx 本机视角的累计字节：rx 是面板发给本机（写 TUN），tx 是本机发给面板（读 TUN）。
	// 面板侧的 rx/tx 方向正好相反，两处都按「本机收到 / 本机发出」命名，避免混淆。
	rx atomic.Uint64
	tx atomic.Uint64
}

// RunAgent 建立隧道并阻塞到连接断开。
//
// 职责边界：
//   - 本函数负责 TUN 设备生命周期（打开/配置/清理）与 WS 收发；
//   - 重连由调用方（cmd/zjagent/tunnel.go）负责，这样能复用 Agent 主循环的退避策略。
//
// 返回时 TUN 设备已被关闭、路由已清理，调用方可直接重试。
func RunAgent(ctx context.Context, cfg AgentConfig) error {
	if !cfg.MeshIP.IsValid() {
		return fmt.Errorf("缺少组网地址")
	}
	if cfg.RelayURL == "" {
		return fmt.Errorf("缺少面板地址")
	}
	mtu := cfg.MTU
	if mtu <= 0 {
		mtu = tun.DefaultMTU
	}

	// 网卡名按平台取：Linux 用 zj0（短、易读），Windows 用 ZJPanel，macOS 交给内核分配。
	name := deviceName()
	prefix := netip.PrefixFrom(cfg.MeshIP, 24)

	dev, err := tun.Open(tun.Config{Name: name, Addr: prefix, MTU: mtu})
	if err != nil {
		return fmt.Errorf("创建 TUN 网卡失败: %w", err)
	}
	actual := dev.Name()
	// 先注册清理，保证任何路径退出都不留黑洞路由。
	defer func() {
		tun.Cleanup(actual)
		_ = dev.Close()
	}()

	if err := tun.Configure(actual, prefix, mtu); err != nil {
		return fmt.Errorf("配置 TUN 网卡失败: %w", err)
	}
	slog.Info("TUN 网卡已就绪", "iface", actual, "addr", prefix.String())

	// 连面板。首帧 hello 声明 role=tunnel；hostId 由面板按 token 反查，
	// 这里不传，避免 Agent 自报身份被冒用。
	opts := cfg.DialOptions
	if opts == nil {
		opts = &websocket.DialOptions{HTTPClient: http.DefaultClient}
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	conn, _, err := websocket.Dial(dialCtx, cfg.RelayURL, opts)
	cancel()
	if err != nil {
		return fmt.Errorf("连接面板隧道失败: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	// 握手：写一帧 JSON 文本，随后全部是二进制 IP 包。
	if err := writeJSON(ctx, conn, map[string]any{"role": "tunnel"}); err != nil {
		return fmt.Errorf("隧道握手失败: %w", err)
	}
	// 等面板回 ready，确认准入通过（未开隧道/无地址会被拒绝）。
	readCtx, rc := context.WithTimeout(ctx, 10*time.Second)
	typ, msg, err := conn.Read(readCtx)
	rc()
	if err != nil {
		return fmt.Errorf("等待隧道准入失败: %w", err)
	}
	if typ != websocket.MessageText {
		return fmt.Errorf("隧道准入响应格式错误")
	}
	if err := checkReady(msg); err != nil {
		return err
	}
	slog.Info("隧道已连通面板", "meshIp", cfg.MeshIP.String(), "iface", actual)
	if cfg.OnUp != nil {
		cfg.OnUp(actual)
	}

	// 写方向改用 NetConn：用写超时而不是每包建 context，每条 Write 仍是一条
	// 二进制消息，IP 包边界不变。读方向仍用 conn.Read，保持完整包语义。
	ctx, cancelAll := context.WithCancel(ctx)
	nc := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	// NetConn 会把底层 ReadLimit 设为 -1；这里恢复成单包上限，防止超长消息。
	conn.SetReadLimit(MaxPacketSize)
	defer nc.Close()
	defer cancelAll()

	t := &AgentTunnel{cfg: cfg, dev: dev, conn: conn, nc: nc}

	// 定期回报累计流量：面板侧连接断开后 UI 仍能看到断开前的用量。
	statsDone := make(chan struct{})
	go func() {
		defer close(statsDone)
		t.reportStatsLoop(ctx)
	}()

	// 两个方向各自一个 goroutine：任一方向出错都要取消整体，否则会留下半死连接。
	errCh := make(chan error, 2)
	go func() { errCh <- t.pumpTunToWS(ctx) }()
	go func() { errCh <- t.pumpWSToTun(ctx) }()

	var runErr error
	select {
	case runErr = <-errCh:
		cancelAll()
		// 另一方向可能还在阻塞读，等它退出避免 goroutine 泄漏。
		<-errCh
	case <-ctx.Done():
		cancelAll()
		runErr = ctx.Err()
	}
	<-statsDone // 等统计 goroutine 收尾，保证最终值已上报
	return runErr
}

// reportStatsLoop 每 10 秒回报一次累计流量，ctx 结束时再报最终值。
func (t *AgentTunnel) reportStatsLoop(ctx context.Context) {
	if t.cfg.OnStats == nil {
		return
	}
	tk := time.NewTicker(10 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			t.cfg.OnStats(t.rx.Load(), t.tx.Load())
			return
		case <-tk.C:
			t.cfg.OnStats(t.rx.Load(), t.tx.Load())
		}
	}
}

// pumpTunToWS TUN → 面板：本机发出的 IP 包。
func (t *AgentTunnel) pumpTunToWS(ctx context.Context) error {
	buf := make([]byte, MaxPacketSize)
	for {
		n, err := t.dev.ReadPacket(ctx, buf)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err() // 主动关停：不要把取消当成读失败
			}
			return fmt.Errorf("读 TUN 失败: %w", err)
		}
		if n == 0 {
			continue
		}
		// 只发 IPv4：组网网段是 IPv4，网卡上可能混入内核自动生成的 IPv6
		// 路由通告/邻居请求，转发过去只会被面板判为非法包计数丢弃。
		if buf[0]>>4 != 4 {
			continue
		}
		// 写超时：面板不可达时不要无限阻塞，交给上层重连。
		if err := t.nc.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return fmt.Errorf("设置隧道写超时失败: %w", err)
		}
		if _, err := t.nc.Write(buf[:n]); err != nil {
			return fmt.Errorf("写隧道失败: %w", err)
		}
		// 清掉写截止时间，避免 NetConn 的空闲 deadline 定时器给下一次写误判。
		_ = t.nc.SetWriteDeadline(time.Time{})
		t.tx.Add(uint64(n))
	}
}

// pumpWSToTun 面板 → TUN：其他主机发来的 IP 包。
func (t *AgentTunnel) pumpWSToTun(ctx context.Context) error {
	for {
		// 必须用 conn.Read 拿到完整消息；NetConn.Read 可能把一条消息拆成多次。
		typ, data, err := t.conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("读隧道失败: %w", err)
		}
		if typ != websocket.MessageBinary || len(data) == 0 {
			continue
		}
		if err := t.dev.WritePacket(data); err != nil {
			return fmt.Errorf("写 TUN 失败: %w", err)
		}
		t.rx.Add(uint64(len(data)))
	}
}

// deviceName 各平台的网卡名。
func deviceName() string {
	return platformDeviceName()
}
