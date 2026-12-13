package portforward

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestValidateSpecAndSources(t *testing.T) {
	base := Spec{
		Name: "web", Enabled: true, ListenAddr: "0.0.0.0", ListenPort: 8080,
		Protocol: ProtoTCP, TargetAddr: "127.0.0.1", TargetPort: 80,
	}
	if err := ValidateSpec(base); err != nil {
		t.Fatal(err)
	}
	bad := base
	bad.TargetAddr = "169.254.169.254"
	if err := ValidateSpec(bad); err == nil {
		t.Fatal("应拒绝云元数据地址")
	}
	bad6 := base
	bad6.ListenAddr = "127.0.0.1"
	bad6.SourceCIDRs = []string{"2001:db8::/32"}
	if err := ValidateSpec(bad6); err == nil {
		t.Fatal("IPv4 监听不允许 IPv6 来源")
	}
	v6 := base
	v6.ListenAddr = "::"
	v6.SourceCIDRs = []string{"2001:db8::/32", "10.0.0.0/8"}
	if err := ValidateSpec(v6); err != nil {
		t.Fatalf(":: 双栈允许混合来源: %v", err)
	}
	bothProxy := base
	bothProxy.Protocol = ProtoBoth
	bothProxy.ProxyProtocol = ProxyProtoV1
	if err := ValidateSpec(bothProxy); err == nil {
		t.Fatal("TCP+UDP 不应允许 PROXY protocol")
	}
	if err := ValidateConflict([]Spec{base}, Spec{ListenAddr: "0.0.0.0", ListenPort: 8080, Protocol: ProtoBoth}); err == nil {
		t.Fatal("0.0.0.0 与 both 应冲突")
	}
	if err := ValidateConflict([]Spec{base}, Spec{ListenAddr: "::1", ListenPort: 8080, Protocol: ProtoTCP}); err != nil {
		t.Fatal("IPv4 通配与具体 IPv6 不应冲突")
	}
	if err := ValidateConflict([]Spec{{ListenAddr: "0.0.0.0", ListenPort: 8080}}, Spec{ListenAddr: "::", ListenPort: 8080}); err == nil {
		t.Fatal(":: 与 0.0.0.0 应冲突")
	}
}

func TestAllowsAnySource(t *testing.T) {
	cases := []struct {
		sources []string
		want    bool
	}{
		{nil, true},
		{[]string{}, true},
		{[]string{"0.0.0.0/0"}, true},
		{[]string{"0.0.0.0/0", "::/0"}, true},
		{[]string{"10.0.0.0/8"}, false},
		{[]string{"203.0.113.9"}, false},
		{[]string{"::/0", "10.0.0.0/8"}, false},
	}
	for _, c := range cases {
		if got := AllowsAnySource(c.sources); got != c.want {
			t.Fatalf("AllowsAnySource(%v)=%v, want %v", c.sources, got, c.want)
		}
	}
	for _, addr := range []string{"", "0.0.0.0", "::"} {
		if !ListenAddrWildcard(addr) {
			t.Fatalf("%q 应视为通配监听", addr)
		}
	}
	if ListenAddrWildcard("127.0.0.1") {
		t.Fatal("具体地址不应视为通配")
	}
}

func TestBuildAllowRulesFamilySplit(t *testing.T) {
	specs := map[uint]Spec{
		1: {ID: 1, Enabled: true, ListenAddr: "0.0.0.0", ListenPort: 8080, Protocol: ProtoTCP, SourceCIDRs: []string{"10.0.0.0/8"}},
		2: {ID: 2, Enabled: true, ListenAddr: "::", ListenPort: 8443, Protocol: ProtoBoth, SourceCIDRs: []string{"2001:db8::/32"}},
		3: {ID: 3, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: 9000, Protocol: ProtoUDP},
	}
	rules := BuildAllowRules(specs)
	if len(rules) < 4 {
		t.Fatalf("规则数量异常: %#v", rules)
	}
	for _, r := range rules {
		if r.Port == 8080 && r.NfProto != "ipv4" {
			t.Fatalf("0.0.0.0 不应生成 IPv6 规则: %#v", r)
		}
		if r.Port == 8443 && r.NfProto == "ipv4" && len(r.Sources) != 0 {
			t.Fatalf("仅有 IPv6 来源时不应生成 IPv4 放行: %#v", r)
		}
		if r.Port == 8443 && r.NfProto == "ipv6" && len(r.Sources) != 1 {
			t.Fatalf(":: 应把 IPv6 来源下沉内核: %#v", r)
		}
	}
	script := PFAllowScript(rules)
	if !strings.Contains(script, "ip saddr { 10.0.0.0/8 } tcp dport 8080 accept") {
		t.Fatal("缺少 IPv4 8080 规则")
	}
	if strings.Contains(script, "meta nfproto ipv6 tcp dport 8080") {
		t.Fatal("0.0.0.0 不应放行 IPv6 8080")
	}
}

func TestManagerTCPRevisionAndTargetHotUpdate(t *testing.T) {
	ctx := context.Background()
	echo1 := startTCPEcho(t)
	defer echo1.Close()
	echo2 := startTCPEcho(t)
	defer echo2.Close()

	listenPort := freePort(t, "tcp")
	mgr := NewManager("", nil)
	defer mgr.Stop()
	spec := Spec{ID: 1, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: listenPort,
		Protocol: ProtoTCP, TargetAddr: "127.0.0.1", TargetPort: addrPort(t, echo1.Addr())}
	if _, err := mgr.Apply(ctx, 1, []Spec{spec}, false); err != nil {
		t.Fatal(err)
	}
	conn := dialTCP(t, listenPort)
	defer conn.Close()
	if _, err := conn.Write([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn, 3); got != "one" {
		t.Fatalf("echo=%q", got)
	}

	if _, err := mgr.Apply(ctx, 0, []Spec{spec}, false); err == nil {
		t.Fatal("旧 revision 应被拒绝")
	}

	spec2 := spec
	spec2.TargetPort = addrPort(t, echo2.Addr())
	st, err := mgr.Apply(ctx, 2, []Spec{spec2}, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != StatusActive || st.AppliedRevision != 2 {
		t.Fatalf("状态异常: %#v", st)
	}
	conn2 := dialTCP(t, listenPort)
	defer conn2.Close()
	if _, err := conn2.Write([]byte("two")); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn2, 3); got != "two" {
		t.Fatalf("新连接应走新目标: %q", got)
	}

	spec3 := spec2
	spec3.Enabled = false
	st, err = mgr.Apply(ctx, 3, []Spec{spec3}, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != StatusDisabled {
		t.Fatalf("停用后应为 disabled: %#v", st)
	}
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", listenPort), time.Second); err == nil {
		c.Close()
		t.Fatal("停用后不应还能连接")
	}
}

func TestManagerUDP(t *testing.T) {
	ctx := context.Background()
	echo, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := echo.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = echo.WriteTo(buf[:n], addr)
		}
	}()

	port := freePort(t, "udp")
	mgr := NewManager("", nil)
	defer mgr.Stop()
	spec := Spec{ID: 7, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: port,
		Protocol: ProtoUDP, TargetAddr: "127.0.0.1", TargetPort: addrPort(t, echo.LocalAddr())}
	if _, err := mgr.Apply(ctx, 1, []Spec{spec}, false); err != nil {
		t.Fatal(err)
	}
	c1, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	if _, err := c1.Write([]byte("udp-one")); err != nil {
		t.Fatal(err)
	}
	_ = c1.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, err := c1.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != "udp-one" {
		t.Fatalf("udp echo=%q", string(buf[:n]))
	}
}

func TestManagerRestore(t *testing.T) {
	echo := startTCPEcho(t)
	defer echo.Close()
	port := freeTCPPort(t)
	path := filepath.Join(t.TempDir(), "portfwd-state.json")
	ctx := context.Background()
	spec := Spec{ID: 7, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: port,
		Protocol: ProtoTCP, TargetAddr: "127.0.0.1", TargetPort: addrPort(t, echo.Addr())}

	m1 := NewManager(path, nil)
	if _, err := m1.Apply(ctx, 3, []Spec{spec}, false); err != nil {
		t.Fatal(err)
	}
	m1.Stop()

	m2 := NewManager(path, nil)
	defer m2.Stop()
	if err := m2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := m2.Status(ctx)
	if st.Revision != 3 || st.AppliedRevision != 3 || st.Status != StatusActive {
		t.Fatalf("恢复后状态不正确: %#v", st)
	}
	conn := dialTCP(t, port)
	defer conn.Close()
	if _, err := conn.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn, 3); got != "abc" {
		t.Fatalf("恢复后的 listener 不可用: %q", got)
	}
}

// TestManagerHotUpdateRelayTarget 覆盖「监听参数不变，只改跨主机中继目标」：
// updateTarget 必须把 Relay 一起热更新，否则编辑规则后旧 worker 会继续按
// 第一次下发的 Relay（甚至 nil）拨号，表现为监听还在但转发到旧目标/直连。
func TestManagerHotUpdateRelayTarget(t *testing.T) {
	ctx := context.Background()
	port := freeTCPPort(t)
	mgr := NewManager("", nil)
	defer mgr.Stop()

	base := Spec{
		ID: 1, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: port,
		Protocol: ProtoTCP, TargetAddr: "10.10.0.3", TargetPort: 5500,
		Relay: &RelayTarget{HostID: 2, DstAddr: "127.0.0.1", DstPort: 5500},
	}
	if _, err := mgr.Apply(ctx, 1, []Spec{base}, false); err != nil {
		t.Fatal(err)
	}

	next := base
	next.Relay = &RelayTarget{HostID: 3, DstAddr: "127.0.0.2", DstPort: 6600}
	if _, err := mgr.Apply(ctx, 2, []Spec{next}, false); err != nil {
		t.Fatal(err)
	}

	w := mgr.workers[listenerKey(ProtoTCP, "127.0.0.1", port)]
	if w == nil {
		t.Fatal("监听参数未变时应复用 listener")
	}
	got := w.spec()
	if got.Relay == nil {
		t.Fatal("热更新后 Relay 丢失，监听器会退化为直连")
	}
	if *got.Relay != *next.Relay {
		t.Fatalf("Relay 未热更新: got=%+v want=%+v", *got.Relay, *next.Relay)
	}
}

func TestManagerTCPHalfClose(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := io.ReadAll(c)
		time.Sleep(30 * time.Millisecond)
		_, _ = c.Write(append([]byte("pong:"), b...))
	}()

	mgr := NewManager("", nil)
	defer mgr.Stop()
	port := freeTCPPort(t)
	_, err = mgr.Apply(context.Background(), 1, []Spec{{
		ID: 1, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: port,
		Protocol: ProtoTCP, TargetAddr: "127.0.0.1", TargetPort: addrPort(t, ln.Addr()),
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	conn := dialTCP(t, port)
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn, 9); got != "pong:ping" {
		t.Fatalf("半关闭后应收到目标回包: %q", got)
	}
}

func TestManagerTargetUnreachableEvent(t *testing.T) {
	closedTarget := freeTCPPort(t)
	port := freeTCPPort(t)
	mgr := NewManager("", nil)
	defer mgr.Stop()
	events := make(chan Event, 4)
	mgr.SetReporter(func(ev Event) { events <- ev })
	_, err := mgr.Apply(context.Background(), 1, []Spec{{
		ID: 1, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: port,
		Protocol: ProtoTCP, TargetAddr: "127.0.0.1", TargetPort: closedTarget,
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	conn := dialTCP(t, port)
	defer conn.Close()
	select {
	case ev := <-events:
		if ev.Kind != "portfwd.target_unreachable" || ev.MappingID != 1 {
			t.Fatalf("事件异常: %#v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("目标不可达未产生事件")
	}
}

func TestUDPNewSessionRate(t *testing.T) {
	w := newWorker(NewManager("", nil), Spec{ID: 1}, listenerKey(ProtoUDP, "127.0.0.1", 0))
	addr := netip.MustParseAddr("203.0.113.9")
	for i := 0; i < udpNewSessionBurst; i++ {
		if !w.allowNewSession(addr) {
			t.Fatalf("前 %d 个会话不应被限速", udpNewSessionBurst)
		}
	}
	if w.allowNewSession(addr) {
		t.Fatal("突发额度用尽后应被限速")
	}
	if !w.allowNewSession(netip.MustParseAddr("198.51.100.7")) {
		t.Fatal("其他客户端 IP 不应被连带限速")
	}
}

func TestManagerUDPPartialBoth(t *testing.T) {
	ctx := context.Background()
	echo := startTCPEcho(t)
	defer echo.Close()

	// 同一端口：UDP 已被外部进程占用，TCP 空闲。
	blocker, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	port := blocker.LocalAddr().(*net.UDPAddr).Port
	probe, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Skipf("端口 %d 的 TCP 侧不可用: %v", port, err)
	}
	probe.Close()

	syncer := &captureSyncer{}
	mgr := NewManager("", syncer)
	defer mgr.Stop()
	spec := Spec{ID: 9, Enabled: true, ListenAddr: "127.0.0.1", ListenPort: port,
		Protocol: ProtoBoth, TargetAddr: "127.0.0.1", TargetPort: addrPort(t, echo.Addr())}
	st, applyErr := mgr.Apply(ctx, 1, []Spec{spec}, false)
	if applyErr == nil {
		t.Fatal("UDP 端口被占用时应返回逐 listener 失败")
	}
	if st.Status != StatusPartial {
		t.Fatalf("TCP 成功 + UDP 失败应为 partial: %#v", st)
	}
	if st.AppliedRevision != 0 {
		t.Fatalf("部分失败不应推进 appliedRevision: %#v", st)
	}
	states := map[string]string{}
	for _, ls := range st.Listeners {
		states[ls.Key] = ls.State
	}
	if states[listenerKey(ProtoTCP, "127.0.0.1", port)] != StateListening {
		t.Fatalf("TCP 应处于 listening: %#v", st.Listeners)
	}
	if states[listenerKey(ProtoUDP, "127.0.0.1", port)] != StateFailed {
		t.Fatalf("UDP 应处于 failed: %#v", st.Listeners)
	}
	// 失败端口不能进 pf_allow，否则可能把占用该端口的其他服务放出去。
	for _, r := range syncer.rules {
		if r.Proto == "udp" && r.Port == port {
			t.Fatalf("失败的 UDP 端口不应生成内核放行: %#v", syncer.rules)
		}
	}
	conn := dialTCP(t, port)
	defer conn.Close()
	if _, err := conn.Write([]byte("tcp")); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, conn, 3); got != "tcp" {
		t.Fatalf("TCP 部分应继续可用: %q", got)
	}
}

type captureSyncer struct {
	rules []AllowRule
}

func (c *captureSyncer) SyncPortForwardAllows(_ context.Context, rules []AllowRule) error {
	c.rules = append([]AllowRule(nil), rules...)
	return nil
}

func startTCPEcho(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln
}

func freePort(t *testing.T, network string) int {
	t.Helper()
	var ln net.Listener
	var pc net.PacketConn
	var err error
	if network == "udp" {
		pc, err = net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		return pc.LocalAddr().(*net.UDPAddr).Port
	}
	ln, err = net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func addrPort(t *testing.T, a net.Addr) int {
	t.Helper()
	switch v := a.(type) {
	case *net.TCPAddr:
		return v.Port
	case *net.UDPAddr:
		return v.Port
	}
	t.Fatalf("未知地址类型 %T", a)
	return 0
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := addrPort(t, ln.Addr())
	_ = ln.Close()
	return port
}

func dialTCP(t *testing.T, port int) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func readN(t *testing.T, c net.Conn, n int) string {
	t.Helper()
	buf := make([]byte, n)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	return string(buf)
}
