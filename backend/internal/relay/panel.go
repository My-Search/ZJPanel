package relay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// AgentExecutor 面板向某台 Agent 下发结构化指令的能力（由 agent.Service 实现）。
// 放在这里作为最小接口，避免 relay 反向依赖 agent 包。
type AgentExecutor interface {
	Exec(hostID uint, kind string, params map[string]any, timeout time.Duration) (ExecResult, error)
	Online(hostID uint) bool
}

// ExecResult 与 agent.result 同形；relay 只关心 OK/Error。
type ExecResult struct {
	OK    bool
	Error string
}

// SpecLookup 面板查询规则与主机信息的能力（由 mesh 服务实现）。
// 中继只做「这条连接该不该被允许」的准入判断，不读 DB。
type SpecLookup interface {
	// AuthorizeEntry 校验入口主机上该规则确实存在、启用，且目标主机可达，
	// 返回目标侧拨号参数。失败返回明确错误。
	AuthorizeEntry(hostID, specID uint) (RelaySpec, error)
}

// RelaySpec 中继准入后得到的转发参数。
type RelaySpec struct {
	DstHostID uint
	DstAddr   string
	DstPort   int
	Proto     string // tcp | udp
	// Local 目标主机是面板自身（内置「本机」伪主机，没有 Agent 连接）：
	// 由面板进程直接拨号，不再下发 relay_accept。原型主场景「远程 → 本机」走这条路径。
	Local bool
}

// Service 面板中继：配对接入的两条 Agent 连接。
type Service struct {
	exec   AgentExecutor
	lookup SpecLookup

	mu      sync.Mutex
	pending map[string]*pendingStream // streamId -> 等待目标 Agent 回连
	tickets map[string]string         // ticket -> streamId
	seq     atomic.Uint64
	active  atomic.Int64 // 已配对、正在转发的中继流（供 UI 展示）
	total   atomic.Int64 // 已准入的全部流：等待配对 + 正在转发
	maxConn int64

	statsMu sync.Mutex
	stats   map[uint]*RuleStats
}

type pendingStream struct {
	streamID string
	ticket   string
	spec     RelaySpec
	created  time.Time
	ready    chan struct{}
	target   *websocket.Conn
	err      error
}

// RuleStats 单条规则的累计中继流量。
type RuleStats struct {
	ActiveConns int64  `json:"activeConns"`
	BytesIn     uint64 `json:"bytesIn"`
	BytesOut    uint64 `json:"bytesOut"`
}

const (
	pairTimeout   = 10 * time.Second
	handshakeWait = 10 * time.Second
	maxConnsLimit = 2048

	// maxRelayMessage 单条 WS 消息上限。coder/websocket 默认只有 32KB，
	// 而 UDP 数据报最大 65507 字节；超过 32KB 会被库以 1009 直接断开。
	maxRelayMessage = 64 * 1024
)

var (
	ErrRelayBusy     = errors.New("中继并发已达上限")
	ErrTargetOffline = errors.New("目标主机 Agent 离线或未就绪")
	ErrPairTimeout   = errors.New("等待目标主机回连超时")
	ErrUnauthorized  = errors.New("中继准入校验失败")
)

func NewService(exec AgentExecutor, lookup SpecLookup) *Service {
	return &Service{
		exec:    exec,
		lookup:  lookup,
		pending: map[string]*pendingStream{},
		tickets: map[string]string{},
		stats:   map[uint]*RuleStats{},
		maxConn: maxConnsLimit,
	}
}

// Stats 返回某规则的累计统计快照。
func (s *Service) Stats(specID uint) RuleStats {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if v := s.stats[specID]; v != nil {
		return *v
	}
	return RuleStats{}
}

// AllStats 返回全部规则的统计快照。
func (s *Service) AllStats() map[uint]RuleStats {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	out := make(map[uint]RuleStats, len(s.stats))
	for k, v := range s.stats {
		out[k] = *v
	}
	return out
}

// ActiveConns 当前活跃中继连接数。
func (s *Service) ActiveConns() int64 { return s.active.Load() }

// acquireTotal 申请一个中继流名额。
//
// total 把「等待目标回连」也计入上限：只统计 active 会让 pending 无上限增长，
// 一条被攻陷的入口 Agent 可以瞬间堆出成千上万条等待流，并逐条触发 relay_accept。
func (s *Service) acquireTotal() bool {
	if s.total.Add(1) > s.maxConn {
		s.total.Add(-1)
		return false
	}
	return true
}

// AcceptEntry 处理入口 Agent 发起的连接：校验准入 → 通知目标 Agent → 等待回连 → 对接。
// 该函数阻塞到整条流转发结束。
func (s *Service) AcceptEntry(ctx context.Context, conn *websocket.Conn, h hello, clientIP string) error {
	if !s.acquireTotal() {
		return ErrRelayBusy
	}
	defer s.total.Add(-1)

	conn.SetReadLimit(maxRelayMessage)
	spec, err := s.lookup.AuthorizeEntry(h.HostID, h.SpecID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	// 以面板的规则为准，避免入口 Agent 传任意目标。
	if h.Proto != spec.Proto {
		return fmt.Errorf("%w: 协议与规则不一致", ErrUnauthorized)
	}
	// 目标不是本机时必须有在线 Agent；本机由面板自己拨号（见下方 localPipe）。
	if !spec.Local && !s.exec.Online(spec.DstHostID) {
		return ErrTargetOffline
	}

	// 目标是本机：面板直接拨号，不走 relay_accept。
	if spec.Local {
		if err := writeJSON(ctx, conn, ready{OK: true}); err != nil {
			return err
		}
		s.active.Add(1)
		defer s.active.Add(-1)
		s.addStat(h.SpecID, 1)
		defer s.addStat(h.SpecID, -1)
		return s.pipeLocal(ctx, h.SpecID, conn, spec)
	}

	streamID := fmt.Sprintf("rs-%d", s.seq.Add(1))
	ticket := randHex(24)
	ps := &pendingStream{
		streamID: streamID, ticket: ticket, spec: spec,
		created: time.Now(), ready: make(chan struct{}),
	}
	s.mu.Lock()
	s.pending[streamID] = ps
	s.tickets[ticket] = streamID
	s.mu.Unlock()
	defer s.dropPending(streamID)

	// 先下发 relay_accept，等目标回连后再放行入口，避免目标未就绪时丢数据。
	go func() {
		res, err := s.exec.Exec(spec.DstHostID, "relay_accept", map[string]any{
			"streamId": streamID,
			"ticket":   ticket,
			"dstAddr":  spec.DstAddr,
			"dstPort":  spec.DstPort,
			"proto":    spec.Proto,
		}, handshakeWait)
		if err != nil {
			s.failPending(streamID, fmt.Errorf("通知目标主机失败: %w", err))
			return
		}
		if !res.OK {
			s.failPending(streamID, fmt.Errorf("目标主机拒绝中继: %s", res.Error))
		}
	}()

	select {
	case <-ps.ready:
		if ps.err != nil {
			return ps.err
		}
	case <-time.After(pairTimeout):
		return ErrPairTimeout
	case <-ctx.Done():
		return ctx.Err()
	}

	if ps.target == nil {
		return fmt.Errorf("目标连接缺失")
	}
	if err := writeJSON(ctx, conn, ready{OK: true}); err != nil {
		// 目标已经回连但入口没收到 ready：不能把目标 WS 留在后台。
		_ = ps.target.CloseNow()
		return err
	}
	s.active.Add(1)
	defer s.active.Add(-1)
	s.addStat(h.SpecID, 1)
	defer s.addStat(h.SpecID, -1)

	slog.Debug("中继配对完成", "stream", streamID, "entry", h.HostID, "dst", spec.DstHostID, "proto", spec.Proto)
	return s.pipe(ctx, h.SpecID, conn, ps.target)
}

// DialTarget 面板直接作为入口：通知目标 Agent 回连，并把回连的 WS 适配成 net.Conn / net.PacketConn。
//
// 用于「本机作为入口」的跨主机规则——本机没有 Agent 进程，无法像远程主机那样自己开
// entry 连接，所以由面板内部直接完成 entry 这一侧。
func (s *Service) DialTarget(ctx context.Context, srcHostID, specID uint, spec RelaySpec) (net.Conn, net.PacketConn, error) {
	if !s.acquireTotal() {
		return nil, nil, ErrRelayBusy
	}
	// 成功返回后，名额随流生命周期释放；所有失败路径在这里兜底。
	released := false
	defer func() {
		if !released {
			s.total.Add(-1)
		}
	}()
	// 准入以面板规则为准（防止内部调用方传任意目标）。
	auth, err := s.lookup.AuthorizeEntry(srcHostID, specID)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	if auth.Proto != spec.Proto {
		return nil, nil, fmt.Errorf("%w: 协议与规则不一致", ErrUnauthorized)
	}
	// 目标是本机时不需要中继，调用方应走直连。
	if auth.Local {
		return nil, nil, fmt.Errorf("目标是本机，无需中继")
	}
	if !s.exec.Online(auth.DstHostID) {
		return nil, nil, ErrTargetOffline
	}

	streamID := fmt.Sprintf("rs-%d", s.seq.Add(1))
	ticket := randHex(24)
	ps := &pendingStream{
		streamID: streamID, ticket: ticket, spec: auth,
		created: time.Now(), ready: make(chan struct{}),
	}
	s.mu.Lock()
	s.pending[streamID] = ps
	s.tickets[ticket] = streamID
	s.mu.Unlock()

	go func() {
		res, err := s.exec.Exec(auth.DstHostID, "relay_accept", map[string]any{
			"streamId": streamID,
			"ticket":   ticket,
			"dstAddr":  auth.DstAddr,
			"dstPort":  auth.DstPort,
			"proto":    auth.Proto,
		}, handshakeWait)
		if err != nil {
			s.failPending(streamID, fmt.Errorf("通知目标主机失败: %w", err))
			return
		}
		if !res.OK {
			s.failPending(streamID, fmt.Errorf("目标主机拒绝中继: %s", res.Error))
		}
	}()

	select {
	case <-ps.ready:
		if ps.err != nil {
			s.dropPending(streamID)
			return nil, nil, ps.err
		}
	case <-time.After(pairTimeout):
		s.dropPending(streamID)
		return nil, nil, ErrPairTimeout
	case <-ctx.Done():
		s.dropPending(streamID)
		return nil, nil, ctx.Err()
	}

	if ps.target == nil {
		s.dropPending(streamID)
		return nil, nil, fmt.Errorf("目标连接缺失")
	}
	s.active.Add(1)
	s.addStat(specID, 1)
	released = true
	target := ps.target
	// pending 由本函数持有：目标连接直接交给调用方，流结束时回收。
	cleanup := func() {
		s.active.Add(-1)
		s.total.Add(-1)
		s.addStat(specID, -1)
		s.dropPending(streamID)
	}

	if auth.Proto == "udp" {
		cctx, ccancel := context.WithCancel(context.Background())
		return nil, &udpPacketConn{conn: target, ctx: cctx, cancel: ccancel, onClose: cleanup}, nil
	}
	nc := websocket.NetConn(context.Background(), target, websocket.MessageBinary)
	target.SetReadLimit(maxRelayMessage) // NetConn 默认把 ReadLimit 设为 -1，恢复上限
	return &wsNetConn{Conn: nc, onClose: cleanup}, nil, nil
}

// wsNetConn 给 websocket.NetConn 挂一个关闭回调，便于面板侧回收统计与 pending 登记。
type wsNetConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *wsNetConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
	})
	return err
}

// AcceptTarget 处理目标 Agent 回连：凭 ticket 认领 pendingStream，并阻塞到连接结束。
//
// hostID 来自 token 反查，不由 Agent 自报。ticket 只证明「拿到了面板下发的一次性
// 随机数」，还必须证明「我是这条规则的目标主机」，两者同时成立才允许认领。
func (s *Service) AcceptTarget(ctx context.Context, conn *websocket.Conn, h hello, hostID uint, clientIP string) error {
	conn.SetReadLimit(maxRelayMessage)

	s.mu.Lock()
	streamID, ok := s.tickets[h.Ticket]
	var ps *pendingStream
	if ok {
		ps = s.pending[streamID]
	}
	if ok && (ps == nil || ps.streamID != h.StreamID) {
		ok = false
	}
	if !ok || ps == nil {
		s.mu.Unlock()
		return fmt.Errorf("中继 ticket 无效或已过期")
	}
	if ps.spec.DstHostID != hostID {
		s.mu.Unlock()
		return fmt.Errorf("中继 ticket 与目标主机不匹配")
	}
	// 配对完成后从 pending/tickets 摘除：后续不再等待，也不再允许重复认领。
	// 流的生命周期由 AcceptEntry/DialTarget 持有，活跃数另计 active。
	delete(s.tickets, h.Ticket)
	delete(s.pending, streamID)
	ps.target = conn
	s.mu.Unlock()

	close(ps.ready)
	// 整条流的生命周期由 AcceptEntry 管理；这里阻塞到连接关闭，避免 handler 提前
	// 返回导致 WS 被关闭。
	<-ctx.Done()
	return ctx.Err()
}

func (s *Service) failPending(streamID string, err error) {
	s.mu.Lock()
	ps := s.pending[streamID]
	s.mu.Unlock()
	if ps == nil {
		return
	}
	ps.err = err
	select {
	case <-ps.ready:
	default:
		close(ps.ready)
	}
}

func (s *Service) dropPending(streamID string) {
	s.mu.Lock()
	ps := s.pending[streamID]
	delete(s.pending, streamID)
	if ps != nil {
		delete(s.tickets, ps.ticket)
	}
	s.mu.Unlock()
}

// pipe 双向转发两条 WS 的二进制消息，直到任一侧关闭。
func (s *Service) pipe(ctx context.Context, specID uint, a, b *websocket.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var errOnce sync.Once
	var firstErr error
	fail := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
			_ = a.Close(websocket.StatusNormalClosure, "")
			_ = b.Close(websocket.StatusNormalClosure, "")
		})
	}

	// a→b 记 BytesIn（客户端 → 目标），b→a 记 BytesOut。
	copySide := func(src, dst *websocket.Conn, count func(uint64)) {
		defer fail(nil)
		for {
			typ, data, err := src.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			count(uint64(len(data)))
			if err := dst.Write(ctx, websocket.MessageBinary, data); err != nil {
				return
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); copySide(a, b, func(n uint64) { s.addBytes(specID, n) }) }()
	go func() { defer wg.Done(); copySide(b, a, func(n uint64) { s.addOutBytes(specID, n) }) }()
	wg.Wait()
	return firstErr
}

// pipeLocal 面板侧直连：把入口 Agent 的 WS 消息接到本地目标（TCP/UDP）。
// 用于目标为内置「本机」伪主机的规则——本机没有 Agent 连接可回连。
func (s *Service) pipeLocal(ctx context.Context, specID uint, conn *websocket.Conn, spec RelaySpec) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	addr := net.JoinHostPort(spec.DstAddr, strconv.Itoa(spec.DstPort))
	if spec.Proto == "udp" {
		return s.pipeLocalUDP(ctx, conn, addr)
	}

	d := net.Dialer{Timeout: dialTimeout}
	up, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "target unreachable")
		return fmt.Errorf("拨号本地目标 %s 失败: %w", addr, err)
	}
	defer up.Close()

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
			s.addBytes(specID, uint64(len(data)))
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
				s.addOutBytes(specID, uint64(n))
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

// pipeLocalUDP 面板侧直连 UDP 目标：一条 WS 消息 = 一个数据报。
func (s *Service) pipeLocalUDP(ctx context.Context, conn *websocket.Conn, addr string) error {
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

// addBytes 累加中继流量（用锁而非 atomic：RuleStats 字段非首字，32 位平台可能未对齐）。
func (s *Service) addBytes(specID uint, n uint64) {
	s.statsMu.Lock()
	st := s.stats[specID]
	if st == nil {
		st = &RuleStats{}
		s.stats[specID] = st
	}
	st.BytesIn += n
	s.statsMu.Unlock()
}

// addOutBytes 累加反方向（目标 → 客户端）流量。
func (s *Service) addOutBytes(specID uint, n uint64) {
	s.statsMu.Lock()
	st := s.stats[specID]
	if st == nil {
		st = &RuleStats{}
		s.stats[specID] = st
	}
	st.BytesOut += n
	s.statsMu.Unlock()
}

func (s *Service) addStat(specID uint, delta int64) {
	s.statsMu.Lock()
	st := s.stats[specID]
	if st == nil {
		st = &RuleStats{}
		s.stats[specID] = st
	}
	st.ActiveConns += delta
	if st.ActiveConns < 0 {
		st.ActiveConns = 0
	}
	s.statsMu.Unlock()
}

// ReadHello 读取并校验连接首帧（JSON）。
func ReadHello(ctx context.Context, conn *websocket.Conn) (hello, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeWait)
	defer cancel()
	typ, data, err := conn.Read(ctx)
	if err != nil {
		return hello{}, err
	}
	if typ != websocket.MessageText {
		return hello{}, fmt.Errorf("首帧必须是 JSON 文本")
	}
	var h hello
	if err := json.Unmarshal(data, &h); err != nil {
		return hello{}, fmt.Errorf("首帧解析失败: %w", err)
	}
	if err := h.validate(); err != nil {
		return hello{}, err
	}
	return h, nil
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeWait)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, b)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
