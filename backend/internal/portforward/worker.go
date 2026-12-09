package portforward

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// defaultMaxConns 用户配置 0（不限）时的安全上限，避免单映射耗尽进程 fd。
const defaultMaxConns = 8192

// 单客户端 IP 的 UDP 新建会话速率：20/s、突发 40，防止伪造源端口泛洪占满 pending 表。
const (
	udpNewSessionRate  = 20
	udpNewSessionBurst = 40
	rateEntryTTL       = 5 * time.Minute
	rateMapLimit       = 16384
)

type clientRate struct {
	tokens float64
	last   time.Time
}

func (w *worker) allowNewSession(addr netip.Addr) bool {
	key := addr.String()
	now := time.Now()
	w.rateMu.Lock()
	defer w.rateMu.Unlock()
	b := w.rates[key]
	if b == nil {
		if len(w.rates) >= rateMapLimit {
			return false
		}
		b = &clientRate{tokens: udpNewSessionBurst, last: now}
		w.rates[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * udpNewSessionRate
		if b.tokens > udpNewSessionBurst {
			b.tokens = udpNewSessionBurst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (w *worker) cleanupRates(now time.Time) {
	w.rateMu.Lock()
	defer w.rateMu.Unlock()
	for key, b := range w.rates {
		if now.Sub(b.last) > rateEntryTTL {
			delete(w.rates, key)
		}
	}
}

type worker struct {
	m        *Manager
	key      string
	id       uint
	proto    Protocol
	addr     string
	port     int
	cfgMu    sync.RWMutex
	cfg      Spec
	stateMu  sync.Mutex
	runState string
	errMsg   string
	conflict bool

	target TargetStore

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	tcpLn net.Listener
	udpPC net.PacketConn

	sem chan struct{}

	counters mappingCounters

	connMu sync.Mutex
	conns  map[*tcpConn]struct{}

	sessMu   sync.Mutex
	sessions map[string]*udpSession
	pending  map[string]*udpSession

	rateMu sync.Mutex
	rates  map[string]*clientRate
}

func newWorker(m *Manager, spec Spec, key string) *worker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &worker{
		m:        m,
		key:      key,
		id:       spec.ID,
		proto:    protocolOfKey(key),
		addr:     spec.ListenAddr,
		port:     spec.ListenPort,
		cfg:      spec,
		runState: StatePending,
		ctx:      ctx,
		cancel:   cancel,
		conns:    map[*tcpConn]struct{}{},
		sessions: map[string]*udpSession{},
		pending:  map[string]*udpSession{},
		rates:    map[string]*clientRate{},
	}
	if spec.MaxConns > 0 {
		w.sem = make(chan struct{}, spec.MaxConns)
	} else {
		// 0 表示“不按用户配置限制”，但仍要有进程级安全上限，避免泛洪耗尽 fd。
		w.sem = make(chan struct{}, defaultMaxConns)
	}
	w.setTarget(spec)
	return w
}

func protocolOfKey(key string) Protocol {
	if strings.HasPrefix(key, "udp/") {
		return ProtoUDP
	}
	return ProtoTCP
}

func (w *worker) spec() Spec {
	w.cfgMu.RLock()
	defer w.cfgMu.RUnlock()
	return w.cfg
}

func (w *worker) setTarget(spec Spec) {
	addr, err := parseTargetAddr(spec.TargetAddr)
	if err != nil {
		return
	}
	if w.m != nil {
		addr = w.m.resolveTarget(addr)
	}
	w.target.Store(netip.AddrPortFrom(addr, uint16(spec.TargetPort)))
}

func (w *worker) stateValue() string {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return w.runState
}

func (w *worker) state() string { return w.stateValue() }

func (w *worker) markListening() {
	w.stateMu.Lock()
	w.runState = StateListening
	w.errMsg = ""
	w.conflict = false
	w.stateMu.Unlock()
}

func (w *worker) markFailed(err error) {
	w.stateMu.Lock()
	w.runState = StateFailed
	w.conflict = IsAddrInUse(err)
	if err != nil {
		w.errMsg = err.Error()
	}
	w.stateMu.Unlock()
}

func (w *worker) status() ListenerStatus {
	w.stateMu.Lock()
	ls := ListenerStatus{
		Key:       w.key,
		MappingID: w.id,
		State:     w.runState,
		Error:     w.errMsg,
		Conflict:  w.conflict,
	}
	w.stateMu.Unlock()
	ls.ActiveConns = int(w.counters.active.Load())
	ls.BytesIn = w.counters.bytesIn.Load()
	ls.BytesOut = w.counters.bytesOut.Load()
	return ls
}

// bind 只创建 socket，不启动 accept。便于 Manager 先 bind 全部再统一启动。
func (w *worker) bind() error {
	addr, _, err := parseListenAddr(w.addr)
	if err != nil {
		return err
	}
	ap := netip.AddrPortFrom(netip.MustParseAddr(addr), uint16(w.port))
	lc := net.ListenConfig{Control: w.control}
	if w.proto == ProtoUDP {
		network := "udp6"
		if addr == "0.0.0.0" {
			network = "udp4"
		} else if a := netip.MustParseAddr(addr); a.Is4() {
			network = "udp4"
		}
		pc, err := lc.ListenPacket(context.Background(), network, ap.String())
		if err != nil {
			w.markFailed(err)
			return err
		}
		w.udpPC = pc
		return nil
	}
	network := "tcp6"
	if addr == "0.0.0.0" {
		network = "tcp4"
	} else if a := netip.MustParseAddr(addr); a.Is4() {
		network = "tcp4"
	}
	ln, err := lc.Listen(context.Background(), network, ap.String())
	if err != nil {
		w.markFailed(err)
		return err
	}
	w.tcpLn = ln
	return nil
}

func (w *worker) start() {
	w.markListening()
	if w.proto == ProtoUDP {
		w.wg.Add(1)
		go w.udpLoop()
		w.startUDPCleanup()
		return
	}
	w.wg.Add(1)
	go w.tcpAcceptLoop()
}

func (w *worker) close() {
	w.cancel()
	if w.tcpLn != nil {
		_ = w.tcpLn.Close()
	}
	if w.udpPC != nil {
		_ = w.udpPC.Close()
	}
	w.connMu.Lock()
	for c := range w.conns {
		c.close()
	}
	w.connMu.Unlock()
	w.sessMu.Lock()
	all := make([]*udpSession, 0, len(w.sessions)+len(w.pending))
	for _, s := range w.sessions {
		all = append(all, s)
	}
	for _, s := range w.pending {
		all = append(all, s)
	}
	w.sessions = map[string]*udpSession{}
	w.pending = map[string]*udpSession{}
	w.sessMu.Unlock()
	for _, s := range all {
		s.close()
	}
	w.wg.Wait()
	w.stateMu.Lock()
	w.runState = StateDisabled
	w.stateMu.Unlock()
}

func (w *worker) updateTarget(spec Spec) {
	old := w.spec()
	w.cfgMu.Lock()
	w.cfg.TargetAddr = spec.TargetAddr
	w.cfg.TargetPort = spec.TargetPort
	w.cfg.DropExistingOnTargetChange = spec.DropExistingOnTargetChange
	// Relay 必须一起热更新：否则「单机映射改成跨主机转发」后，监听器仍按旧
	// Relay=nil 直连，目标改成跨主机规则后又会继续走旧中继目标。监听参数没变
	// 时 needsRebuild 为 false，不在这里更新就永远不生效。
	w.cfg.Relay = cloneRelayTarget(spec.Relay)
	w.cfgMu.Unlock()
	w.setTarget(spec)
	if old.TargetAddr != spec.TargetAddr || old.TargetPort != spec.TargetPort ||
		!relayTargetEqual(old.Relay, spec.Relay) {
		if spec.DropExistingOnTargetChange {
			w.dropExisting()
		}
		if w.proto == ProtoUDP {
			// UDP 会话缓存了旧上游 socket，目标变更必须清空重建。
			w.dropSessions()
		}
	}
}

// cloneRelayTarget 复制中继目标，避免配置快照与 Manager 传入的 Spec 共享指针
// （后续 Apply 重建 spec 时不会被旧 worker 读到改了一半的值）。
func cloneRelayTarget(r *RelayTarget) *RelayTarget {
	if r == nil {
		return nil
	}
	cp := *r
	return &cp
}

func relayTargetEqual(a, b *RelayTarget) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (w *worker) dropExisting() {
	w.connMu.Lock()
	for c := range w.conns {
		c.close()
	}
	w.connMu.Unlock()
	w.dropSessions()
}

func (w *worker) dropSessions() {
	w.sessMu.Lock()
	all := make([]*udpSession, 0, len(w.sessions)+len(w.pending))
	for _, s := range w.sessions {
		all = append(all, s)
	}
	for _, s := range w.pending {
		all = append(all, s)
	}
	w.sessions = map[string]*udpSession{}
	w.pending = map[string]*udpSession{}
	w.sessMu.Unlock()
	for _, s := range all {
		s.close()
	}
}

func (w *worker) acquire() bool {
	if w.sem != nil {
		select {
		case w.sem <- struct{}{}:
		default:
			return false
		}
	}
	w.counters.active.Add(1)
	return true
}

func (w *worker) release() {
	w.counters.active.Add(-1)
	if w.sem != nil {
		<-w.sem
	}
}

func (w *worker) trackConn(c *tcpConn) {
	w.connMu.Lock()
	w.conns[c] = struct{}{}
	w.connMu.Unlock()
}

func (w *worker) untrackConn(c *tcpConn) {
	w.connMu.Lock()
	delete(w.conns, c)
	w.connMu.Unlock()
}

func (w *worker) targetAddr() netip.AddrPort {
	return w.target.Load()
}

func (w *worker) logDialError(err error) {
	// 运行期拨号失败不应把 listner 标 failed；面板通过事件观察。
	_ = err
}

func (w *worker) String() string { return fmt.Sprintf("%s id=%d", w.key, w.id) }

func needsRebuild(old, next Spec) bool {
	if old.ListenAddr != next.ListenAddr || old.ListenPort != next.ListenPort || old.Protocol != next.Protocol {
		return true
	}
	if old.MaxConns != next.MaxConns || old.ProxyProtocol != next.ProxyProtocol {
		return true
	}
	if len(old.SourceCIDRs) != len(next.SourceCIDRs) {
		return true
	}
	for i := range old.SourceCIDRs {
		if old.SourceCIDRs[i] != next.SourceCIDRs[i] {
			return true
		}
	}
	return false
}
