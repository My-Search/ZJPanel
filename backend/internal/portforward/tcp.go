package portforward

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"zjpanel/backend/internal/i18n"
)

type tcpConn struct {
	client   net.Conn
	upstream net.Conn
	once     sync.Once
}

func (c *tcpConn) close() {
	c.once.Do(func() {
		if c.upstream != nil {
			_ = c.upstream.Close()
		}
		if c.client != nil {
			_ = c.client.Close()
		}
	})
}

func (w *worker) tcpAcceptLoop() {
	defer w.wg.Done()
	for {
		conn, err := w.tcpLn.Accept()
		if err != nil {
			if w.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			slog.Warn("端口转发 accept 失败", "key", w.key, "err", err)
			w.markFailed(err)
			continue
		}
		spec := w.spec()
		if !SourceMatches(spec.SourceCIDRs, remoteAddr(conn)) {
			_ = conn.Close()
			continue
		}
		if !w.acquire() {
			w.m.emitEvent("portfwd.session_limit", w.id, i18n.L("portforward.event.session_limit_conn", map[string]any{"key": w.key}))
			_ = conn.Close()
			continue
		}
		go w.serveTCP(conn)
	}
}

func (w *worker) serveTCP(client net.Conn) {
	defer w.release()
	defer client.Close()
	if tc, ok := client.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}

	spec := w.spec()
	upstream, err := w.m.connDialer().DialTCP(w.ctx, spec)
	if err != nil {
		slog.Warn("端口转发上游拨号失败", "key", w.key, "target", w.targetAddr().String(), "err", err)
		w.m.emitEvent("portfwd.target_unreachable", w.id,
			i18n.L("portforward.event.tcp_dial_failed", map[string]any{
				"key": w.key, "target": w.targetAddr().String(), "error": err,
			}))
		return
	}
	defer upstream.Close()
	if tc, ok := upstream.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}

	c := &tcpConn{client: client, upstream: upstream}
	w.trackConn(c)
	defer w.untrackConn(c)
	defer c.close()

	if spec.ProxyProtocol != ProxyProtoNone {
		if err := writeProxyHeader(upstream, client, spec.ProxyProtocol); err != nil {
			slog.Warn("端口转发写入 PROXY protocol 失败", "key", w.key, "err", err)
			return
		}
	}

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(&countWriter{w: upstream, n: &w.counters.bytesIn}, client)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(&countWriter{w: client, n: &w.counters.bytesOut}, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	// 等两个方向都结束再关闭：单向 EOF 只做 CloseWrite，保留另一方向的半关闭响应。
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func remoteAddr(c net.Conn) netip.Addr {
	if a, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		return a.AddrPort().Addr().Unmap()
	}
	if a, ok := AddrFromNetAddr(c.RemoteAddr()); ok {
		return a
	}
	return netip.Addr{}
}

// writeProxyHeader 支持 v1 文本与 v2 二进制；目标不支持时由上游自行处理。
func writeProxyHeader(w io.Writer, client net.Conn, version ProxyProtocolVersion) error {
	src, _ := client.RemoteAddr().(*net.TCPAddr)
	dst, _ := client.LocalAddr().(*net.TCPAddr)
	if src == nil || dst == nil {
		if version == ProxyProtoV1 {
			_, err := io.WriteString(w, "PROXY UNKNOWN\r\n")
			return err
		}
		return fmt.Errorf("客户端地址不是 TCP")
	}
	sa := src.AddrPort().Addr().Unmap()
	da := dst.AddrPort().Addr().Unmap()
	if version == ProxyProtoV1 {
		proto := "TCP4"
		if !sa.Is4() {
			proto = "TCP6"
		}
		_, err := fmt.Fprintf(w, "PROXY %s %s %s %d %d\r\n", proto, sa.String(), da.String(), src.Port, dst.Port)
		return err
	}
	if version != ProxyProtoV2 {
		return nil
	}
	header := make([]byte, 16)
	copy(header[:12], []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A})
	header[12] = 0x21 // version 2 + PROXY command
	if sa.Is4() {
		header[13] = 0x11 // AF_INET + STREAM
		binary.BigEndian.PutUint16(header[14:16], 12)
		buf := make([]byte, 12)
		a4 := sa.As4()
		copy(buf[0:4], a4[:])
		b4 := da.As4()
		copy(buf[4:8], b4[:])
		binary.BigEndian.PutUint16(buf[8:10], uint16(src.Port))
		binary.BigEndian.PutUint16(buf[10:12], uint16(dst.Port))
		_, err := w.Write(append(header, buf...))
		return err
	}
	header[13] = 0x21 // AF_INET6 + STREAM
	binary.BigEndian.PutUint16(header[14:16], 36)
	buf := make([]byte, 36)
	a16 := sa.As16()
	copy(buf[0:16], a16[:])
	b16 := da.As16()
	copy(buf[16:32], b16[:])
	binary.BigEndian.PutUint16(buf[32:34], uint16(src.Port))
	binary.BigEndian.PutUint16(buf[34:36], uint16(dst.Port))
	_, err := w.Write(append(header, buf...))
	return err
}

type countWriter struct {
	w io.Writer
	n *atomic.Uint64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		c.n.Add(uint64(n))
	}
	return n, err
}
