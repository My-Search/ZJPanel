package meshtun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	conn   *websocket.Conn
	cancel context.CancelFunc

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
	tc := &tunnelConn{hostID: hostID, conn: conn, cancel: cancel, up: true}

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

	defer func() {
		cancel()
		s.mu.Lock()
		// 只删自己：期间可能已有新连接接管，不能误删。
		if s.tunnels[hostID] == tc {
			delete(s.tunnels, hostID)
		}
		s.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
		slog.Info("隧道已断开", "host", hostID)
	}()

	for {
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
	}
}

// route 按目的地址把包转发给目标主机。
func (s *Service) route(pkt []byte, from *tunnelConn) {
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
	if to == nil {
		from.addDrop()
		return
	}

	// 写超时防止某个目标主机卡死拖住整条转发链路。
	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := to.conn.Write(wctx, websocket.MessageBinary, pkt); err != nil {
		to.setUp(false)
		from.addDrop()
		return
	}
	to.addTx(len(pkt))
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
