package portforward

import (
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"zjpanel/backend/internal/i18n"
)

const (
	udpPendingTimeout = 10 * time.Second
	udpActiveTimeout  = 90 * time.Second
	udpCleanupTick    = 15 * time.Second
)

type udpSession struct {
	w        *worker
	key      string
	client   netip.AddrPort
	upstream net.PacketConn
	last     atomic.Int64
	pending  atomic.Bool
	closed   atomic.Bool
	once     sync.Once
	acquired bool
}

func (w *worker) udpLoop() {
	defer w.wg.Done()
	buf := make([]byte, 65535)
	for {
		n, from, err := w.udpPC.ReadFrom(buf)
		if err != nil {
			if w.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			slog.Warn("端口转发 UDP 读取失败", "key", w.key, "err", err)
			continue
		}
		ua, ok := from.(*net.UDPAddr)
		if !ok {
			continue
		}
		client := ua.AddrPort()
		client = netip.AddrPortFrom(client.Addr().Unmap(), client.Port())
		spec := w.spec()
		if !SourceMatches(spec.SourceCIDRs, client.Addr()) {
			continue
		}
		w.counters.bytesIn.Add(uint64(n))
		s := w.getOrCreateSession(client)
		if s == nil {
			continue
		}
		s.touch()
		if err := s.send(buf[:n]); err != nil {
			slog.Warn("端口转发 UDP 上游发送失败", "key", w.key, "err", err)
			w.m.emitEvent("portfwd.target_unreachable", w.id,
				i18n.L("portforward.event.udp_send_failed", map[string]any{
					"key": w.key, "target": w.targetAddr().String(), "error": err,
				}))
			s.close()
		}
	}
}

func (w *worker) getOrCreateSession(client netip.AddrPort) *udpSession {
	key := client.String()
	w.sessMu.Lock()
	if s := w.sessions[key]; s != nil {
		w.sessMu.Unlock()
		return s
	}
	if s := w.pending[key]; s != nil {
		w.sessMu.Unlock()
		return s
	}
	w.sessMu.Unlock()

	if !w.allowNewSession(client.Addr()) {
		w.m.emitEvent("portfwd.session_limit", w.id, i18n.L("portforward.event.udp_session_fast", map[string]any{
			"key": w.key, "client": client.Addr(),
		}))
		return nil
	}

	if !w.acquire() {
		if !w.evictOldestPending() {
			w.m.emitEvent("portfwd.session_limit", w.id, i18n.L("portforward.event.session_limit_max", map[string]any{"key": w.key}))
			return nil
		}
		if !w.acquire() {
			w.m.emitEvent("portfwd.session_limit", w.id, i18n.L("portforward.event.session_limit_max", map[string]any{"key": w.key}))
			return nil
		}
	}

	// 先检查 pending 上限，防止单包泛洪瞬间占满会话表。
	if w.pendingCount() >= w.pendingLimit() {
		if !w.evictOldestPending() {
			w.release()
			w.m.emitEvent("portfwd.session_limit", w.id, i18n.L("portforward.event.session_limit_pending", map[string]any{"key": w.key}))
			return nil
		}
	}

	spec := w.spec()
	up, err := w.m.connDialer().ListenUDP(w.ctx, spec)
	if err != nil {
		w.release()
		slog.Warn("端口转发 UDP 上游 socket 创建失败", "key", w.key, "err", err)
		w.m.emitEvent("portfwd.target_unreachable", w.id,
			i18n.L("portforward.event.udp_socket_failed", map[string]any{"key": w.key, "error": err}))
		return nil
	}
	s := &udpSession{w: w, key: key, client: client, upstream: up, acquired: true}
	s.pending.Store(true)
	s.touch()

	w.sessMu.Lock()
	if w.ctx.Err() != nil {
		w.sessMu.Unlock()
		s.close()
		return nil
	}
	// 并发首包可能同时创建两个 session；第二个必须丢弃并复用已登记的那个。
	if existing := w.sessions[key]; existing != nil {
		w.sessMu.Unlock()
		s.close()
		return existing
	}
	if existing := w.pending[key]; existing != nil {
		w.sessMu.Unlock()
		s.close()
		return existing
	}
	w.pending[key] = s
	w.sessMu.Unlock()

	w.wg.Add(1)
	go w.readUpstream(s)
	return s
}

func (w *worker) readUpstream(s *udpSession) {
	defer w.wg.Done()
	buf := make([]byte, 65535)
	for {
		n, _, err := s.upstream.ReadFrom(buf)
		if err != nil {
			if s.closed.Load() || w.ctx.Err() != nil {
				return
			}
			w.m.emitEvent("portfwd.target_unreachable", w.id,
				i18n.L("portforward.event.udp_read_failed", map[string]any{
					"key": w.key, "target": w.targetAddr().String(), "error": err,
				}))
			continue
		}
		if s.pending.Load() {
			s.pending.Store(false)
			w.promoteSession(s)
		}
		s.touch()
		w.counters.bytesOut.Add(uint64(n))
		if _, err := w.udpPC.WriteTo(buf[:n], net.UDPAddrFromAddrPort(s.client)); err != nil {
			if w.ctx.Err() != nil {
				return
			}
		}
	}
}

func (w *worker) promoteSession(s *udpSession) {
	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	delete(w.pending, s.key)
	if w.sessions[s.key] == nil {
		w.sessions[s.key] = s
	}
}

func (w *worker) removeSession(s *udpSession) {
	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	if w.sessions[s.key] == s {
		delete(w.sessions, s.key)
	}
	if w.pending[s.key] == s {
		delete(w.pending, s.key)
	}
}

func (w *worker) pendingLimit() int {
	max := w.spec().MaxConns
	if max <= 0 {
		return 1024
	}
	lim := max * 20 / 100
	if lim < 16 {
		lim = 16
	}
	if lim > 1024 {
		lim = 1024
	}
	return lim
}

func (w *worker) pendingCount() int {
	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	return len(w.pending)
}

func (w *worker) evictOldestPending() bool {
	w.sessMu.Lock()
	var oldest *udpSession
	for _, s := range w.pending {
		if oldest == nil || s.last.Load() < oldest.last.Load() {
			oldest = s
		}
	}
	if oldest == nil {
		w.sessMu.Unlock()
		return false
	}
	delete(w.pending, oldest.key)
	w.sessMu.Unlock()
	oldest.close()
	return true
}

func (w *worker) cleanupSessions() {
	w.sessMu.Lock()
	active := make([]*udpSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		active = append(active, s)
	}
	pending := make([]*udpSession, 0, len(w.pending))
	for _, s := range w.pending {
		pending = append(pending, s)
	}
	w.sessMu.Unlock()

	now := time.Now()
	for _, s := range active {
		if now.Sub(s.lastTime()) > udpActiveTimeout {
			s.close()
		}
	}
	for _, s := range pending {
		if now.Sub(s.lastTime()) > udpPendingTimeout {
			s.close()
		}
	}
	w.cleanupRates(now)
}

func (w *worker) startUDPCleanup() {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		tick := time.NewTicker(udpCleanupTick)
		defer tick.Stop()
		for {
			select {
			case <-w.ctx.Done():
				return
			case <-tick.C:
				w.cleanupSessions()
			}
		}
	}()
}

func (s *udpSession) touch() {
	s.last.Store(time.Now().UnixNano())
}

func (s *udpSession) lastTime() time.Time {
	return time.Unix(0, s.last.Load())
}

func (s *udpSession) send(payload []byte) error {
	_, err := s.upstream.WriteTo(payload, net.UDPAddrFromAddrPort(s.w.targetAddr()))
	return err
}

func (s *udpSession) close() {
	s.once.Do(func() {
		s.closed.Store(true)
		_ = s.upstream.Close()
		s.w.removeSession(s)
		if s.acquired {
			s.w.release()
		}
	})
}
