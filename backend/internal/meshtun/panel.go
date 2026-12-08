package meshtun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Lookup 面板查询隧道准入信息的能力（由 mesh.Service 实现）。
// 放在这里作为最小接口，避免 meshtun 反向依赖 mesh 包。
type Lookup interface {
	// AuthorizeTunnel 校验该主机可以建隧道，返回它的组网地址。
	AuthorizeTunnel(hostID uint) (netip.Addr, error)
	// ResolveMeshIP 按组网地址反查主机 ID（0 表示不存在）。
	ResolveMeshIP(addr netip.Addr) uint
}

// 隧道状态（与 model.SshHost.TunnelStatus 的取值一致）。
const (
	StatusDisabled = "disabled"
	StatusPending  = "pending"
	StatusUp       = "up"
	StatusDown     = "down"
	StatusError    = "error"
)

const (
	// sendQueueSize 单条隧道发往目标主机的有界队列长度。
	// 隧道是尽力而为的 IP 转发：目标变慢时丢包并计数，绝不能阻塞源主机的读循环。
	sendQueueSize = 256
	// writeTimeout 单次写目标隧道的上限。超时即关闭该目标隧道，交给 Agent 重连。
	writeTimeout = 5 * time.Second
)

// Stats 一条隧道的收发统计（面板侧按主机累计）。
type Stats struct {
	HostID uint   `json:"hostId"`
	Up     bool   `json:"up"`
	Rx     uint64 `json:"rx"` // 该主机上传给面板的字节
	Tx     uint64 `json:"tx"` // 面板发给该主机的字节
	Drops  uint64 `json:"drops"`
}

// tunnelConn 面板侧持有的一条主机隧道。
type tunnelConn struct {
	hostID uint
	meshIP netip.Addr // 该主机获准使用的组网源地址，逐包校验防伪造
	conn   *websocket.Conn
	nc     net.Conn // websocket.NetConn：按消息读写，可设写超时，避免每包建 context
	ctx    context.Context
	cancel context.CancelFunc

	// send 由目标主机独占的写队列；只有 writeLoop 一个 goroutine 写这个 conn。
	send chan []byte
	wg   sync.WaitGroup

	mu    sync.Mutex
	rx    uint64
	tx    uint64
	drops uint64
	// up 反映最近一次读写是否正常，供 Overview 展示。
	up bool
}

func (t *tunnelConn) snapshot() Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	return Stats{HostID: t.hostID, Up: t.up, Rx: t.rx, Tx: t.tx, Drops: t.drops}
}

func (t *tunnelConn) addRx(n int)  { t.mu.Lock(); t.rx += uint64(n); t.mu.Unlock() }
func (t *tunnelConn) addTx(n int)  { t.mu.Lock(); t.tx += uint64(n); t.mu.Unlock() }
func (t *tunnelConn) addDrop()     { t.mu.Lock(); t.drops++; t.mu.Unlock() }
func (t *tunnelConn) setUp(v bool) { t.mu.Lock(); t.up = v; t.mu.Unlock() }
func (t *tunnelConn) isUp() bool   { t.mu.Lock(); defer t.mu.Unlock(); return t.up }

// Service 面板侧的隧道路由表。
//
// 每条主机隧道一个 goroutine 读，转发时直接写目标主机的 conn
// （coder/websocket 的写是可并发的，库内有写锁）。
type Service struct {
	lookup Lookup

	mu      sync.RWMutex
	tunnels map[uint]*tunnelConn // hostID → 隧道
}

func New(lookup Lookup) *Service {
	return &Service{lookup: lookup, tunnels: map[uint]*tunnelConn{}}
}

// ErrNotAuthorized 该主机没有开启隧道或缺少组网地址。
var ErrNotAuthorized = errors.New("该主机未启用隧道")

// Accept 接管一条隧道连接并开始转发，直到连接断开。
//
// 同一主机重复连入时，旧连接会被主动关闭（Agent 重连时旧连接往往已半死，
// 不关会让路由表指向一个发不出去包的 conn）。
func (s *Service) Accept(ctx context.Context, hostID uint, conn *websocket.Conn) error {
	if s.lookup == nil {
		return fmt.Errorf("隧道准入未装配")
	}
	myAddr, err := s.lookup.AuthorizeTunnel(hostID)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	// 写方向用 NetConn：Write 支持 SetWriteDeadline，避免每包建一个 context/timer，
	// 且每条 Write 仍对应一条二进制消息，IP 包边界不变。读方向仍用 conn.Read，
	// 因为 NetConn.Read 是流式语义，可能拆开单条消息，不能用来收 IP 包。
	nc := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	// NetConn 会把底层 ReadLimit 设为 -1；这里恢复成单包上限，防止恶意超长消息。
	conn.SetReadLimit(MaxPacketSize)

	tc := &tunnelConn{
		hostID: hostID, meshIP: myAddr,
		conn: conn, nc: nc, ctx: ctx, cancel: cancel,
		send: make(chan []byte, sendQueueSize), up: true,
	}
	// 先把 writer 计入 WaitGroup，再让 tc 进入路由表：
	// 否则 CloseHost 可能在 Add 之前 Wait，留下一个没人等待的 writer。
	tc.wg.Add(1)

	s.mu.Lock()
	old := s.tunnels[hostID]
	s.tunnels[hostID] = tc
	s.mu.Unlock()
	if old != nil {
		// 旧连接让位：先取消它的读循环再关闭。
		old.cancel()
		_ = old.conn.Close(websocket.StatusNormalClosure, "replaced")
	}
	slog.Info("隧道已建立", "host", hostID, "meshIp", myAddr)

	go tc.writeLoop()

	defer func() {
		cancel()
		tc.wg.Wait()
		s.mu.Lock()
		// 只删自己：期间可能已有新连接接管，不能误删。
		if s.tunnels[hostID] == tc {
			delete(s.tunnels, hostID)
		}
		s.mu.Unlock()
		_ = nc.Close()
		slog.Info("隧道已断开", "host", hostID)
	}()

	for {
		// 读仍走 conn.Read：IP 包必须保持「一条 WS 消息 = 一个完整包」的边界。
		// NetConn.Read 是流式语义，可能把一条消息拆成多次返回，不能用于收包。
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return nil // 正常断开不当作错误向上抛
		}
		if typ != websocket.MessageBinary {
			continue
		}
		tc.addRx(len(data))
		s.route(data, tc)
	}
}

// writeLoop 单 goroutine 消费发往该主机的包。
//
// 多个源主机可能同时向同一目标投递；coder/websocket 虽允许并发写，但会在内部
// 串行化。集中到一个 writer 后，慢目标只影响自己的队列（满则丢包计数），
// 不会把源主机的读循环拖住。
func (t *tunnelConn) writeLoop() {
	defer t.wg.Done()
	for {
		select {
		case <-t.ctx.Done():
			return
		case pkt := <-t.send:
			if err := t.nc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
				t.setUp(false)
				_ = t.conn.CloseNow()
				return
			}
			if _, err := t.nc.Write(pkt); err != nil {
				t.setUp(false)
				_ = t.conn.CloseNow()
				return
			}
			// 必须清掉写截止时间：NetConn 的 deadline 定时器在空闲超时后会
			// 把 writeExpired 置位，下一次写会误判失败。写完即清，空闲期不再带定时器。
			_ = t.nc.SetWriteDeadline(time.Time{})
			t.addTx(len(pkt))
		}
	}
}

// CloseHost 关闭该主机当前的隧道连接（删主机/换绑时用），并取消其读循环。
// Accept 的 defer 只删自己，这里先摘表再关，旧连接不会被误留。
func (s *Service) CloseHost(hostID uint) {
	s.mu.Lock()
	tc := s.tunnels[hostID]
	delete(s.tunnels, hostID)
	s.mu.Unlock()
	if tc != nil {
		tc.cancel()
		// 换绑场景旧机器可能已卸载/断网，不等 close 握手，直接断 TCP。
		_ = tc.conn.CloseNow()
		tc.wg.Wait()
	}
}

// route 按目的地址把包转发给目标主机。
func (s *Service) route(pkt []byte, from *tunnelConn) {
	// 先校验源地址归属：隧道连接已由 token 认证过主机身份，包里的源地址也必须
	// 等于该主机的组网地址，否则就是冒用其他节点。放在目的查找之前，后续 ACL
	// 才能信任 from 的身份。
	src, err := IPv4Src(pkt)
	if err != nil || src != from.meshIP {
		from.addDrop()
		return
	}
	dst, err := IPv4Dst(pkt)
	if err != nil {
		from.addDrop()
		return
	}
	targetID := s.lookup.ResolveMeshIP(dst)
	if targetID == 0 || targetID == from.hostID {
		// 目标不在组网里（或发给自己）：丢弃。发回 ICMP 不可达需要伪造源地址，
		// 首版只计数，靠 UI 上的 drops 暴露问题。
		from.addDrop()
		return
	}

	s.mu.RLock()
	to := s.tunnels[targetID]
	s.mu.RUnlock()
	if to == nil || !to.isUp() {
		from.addDrop()
		return
	}

	// 入队即返回。目标变慢时只丢发往该目标的包并计数，源主机读循环继续，
	// 不会因为一个慢目标拖住它发往其他主机的全部流量。
	select {
	case to.send <- pkt:
	case <-to.ctx.Done():
		from.addDrop()
	default:
		from.addDrop()
	}
}

// Close 关闭全部隧道（面板停机时调用）。
func (s *Service) Close() {
	s.mu.Lock()
	tunnels := s.tunnels
	s.tunnels = map[uint]*tunnelConn{}
	s.mu.Unlock()
	for _, t := range tunnels {
		t.cancel()
		_ = t.conn.Close(websocket.StatusGoingAway, "panel shutdown")
	}
	for _, t := range tunnels {
		t.wg.Wait()
	}
}

// Stats 返回全部隧道的统计快照。
func (s *Service) Stats() []Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Stats, 0, len(s.tunnels))
	for _, t := range s.tunnels {
		out = append(out, t.snapshot())
	}
	return out
}

// StatsFor 单台主机的隧道统计；未建隧道返回零值 + false。
func (s *Service) StatsFor(hostID uint) (Stats, bool) {
	s.mu.RLock()
	t := s.tunnels[hostID]
	s.mu.RUnlock()
	if t == nil {
		return Stats{}, false
	}
	return t.snapshot(), true
}

// Online 该主机当前是否有隧道。
func (s *Service) Online(hostID uint) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tunnels[hostID] != nil
}
