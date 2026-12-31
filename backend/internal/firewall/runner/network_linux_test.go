package runner

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"zjpanel/backend/internal/firewall"
)

// 仅在显式启用的 Linux 测试机运行。网关、客户端和容器各有全新 netns，
// 不挂宿主接口、不配置默认路由，不在宿主网络空间调用 nft。
func TestFirewallIsolatedNetwork(t *testing.T) {
	if os.Getenv("ZJ_TEST_FW_NETNS") != "1" {
		t.Skip("requires Linux network namespaces, iproute2, nsenter and nft")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const run = "-test.run=^TestFirewallIsolatedNetwork$"
	switch os.Getenv("ZJP_TEST_FW_ROLE") {
	case "":
		cmd := exec.CommandContext(t.Context(), exe, run, "-test.v")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
		cmd.Env = append(os.Environ(), "ZJP_TEST_FW_ROLE=gateway", "ZJP_TEST_FW_PARENT="+strconv.Itoa(os.Getpid()))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("隔离测试失败: %v\n%s", err, out)
		}
		return
	case "client":
		testConnections(t)
		return
	case "app":
		listenTestTCP(t, "192.0.2.2:18080")
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		return
	case "gateway":
		if os.Getenv("ZJP_TEST_FW_PARENT") != strconv.Itoa(os.Getppid()) {
			t.Fatal("missing test parent")
		}
		parent, e1 := os.Stat(fmt.Sprintf("/proc/%d/ns/net", os.Getppid()))
		self, e2 := os.Stat("/proc/self/ns/net")
		interfaces, e3 := net.Interfaces()
		if e1 != nil || e2 != nil || e3 != nil || os.SameFile(parent, self) || len(interfaces) != 1 || interfaces[0].Name != "lo" {
			t.Fatal("refusing to run outside a fresh network namespace")
		}
	default:
		t.Fatal("unknown test role")
	}
	call := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	peer := func(name, subnet, route string) []string {
		t.Helper()
		child := exec.CommandContext(t.Context(), "sleep", "120")
		child.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
		pid := strconv.Itoa(child.Process.Pid)
		enter := []string{"nsenter", "-t", pid, "-n", "--"}
		call("ip", "link", "add", name, "type", "veth", "peer", "name", "end0", "netns", pid)
		call("ip", "addr", "add", subnet+".1/24", "dev", name)
		call("ip", "link", "set", name, "up")
		call(append(enter, "ip", "addr", "add", subnet+".2/24", "dev", "end0")...)
		call(append(enter, "ip", "link", "set", "end0", "up")...)
		if route != "" {
			call(append(enter, "ip", "route", "add", route, "via", subnet+".1")...)
		}
		return enter
	}
	client := peer("wan0", "198.51.100", "")
	call("ip", "-6", "addr", "add", "2001:db8:1::1/64", "dev", "wan0", "nodad")
	call(append(client, "ip", "-6", "addr", "add", "2001:db8:1::2/64", "dev", "end0", "nodad")...)
	app := peer("svc0", "192.0.2", "198.51.100.0/24")
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	child := func(enter []string, role string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), enter[0], append(enter[1:], exe, run)...)
		cmd.Env = append(os.Environ(), "ZJP_TEST_FW_ROLE="+role)
		return cmd
	}
	server := child(app, "app")
	in, err := server.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = server.Wait() })
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("app: %s %v", line, err)
	}
	listenTestTCP(t, "198.51.100.1:18080")
	listenTestTCP(t, "198.51.100.1:18090")
	listenTestTCP(t, "[2001:db8:1::1]:18090")
	udp, err := net.ListenPacket("udp4", "198.51.100.1:18080")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udp.Close() })
	go func() {
		var b [1]byte
		for {
			_, addr, err := udp.ReadFrom(b[:])
			if err != nil {
				return
			}
			_, _ = udp.WriteTo(b[:], addr)
		}
	}()
	// 两个发布端口映射到同一应用；放行其中一个不能改变另一个的结果。
	call("nft", "add", "table", "ip", "fixture")
	call("nft", "add", "chain", "ip", "fixture", "pre", "{ type nat hook prerouting priority dstnat; }")
	call("nft", "add", "rule", "ip", "fixture", "pre", "tcp", "dport", "{ 18100, 18101 }", "dnat", "to", "192.0.2.2:18080")
	verify := func(phase string) {
		t.Helper()
		cmd := child(client, "client")
		cmd.Env = append(cmd.Env, "ZJP_TEST_FW_PHASE="+phase)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", phase, err, out)
		}
	}
	verify("baseline")
	r := New(t.TempDir() + "/firewall.json")
	req := Request{Revision: 1, Enabled: true, LocalMode: true, PanelPort: 18090, AllowConflict: true, Rules: []firewall.Rule{
		{Enabled: true, Proto: "tcp", PortSpec: "18080"},
		{Enabled: true, Proto: "tcp", PortSpec: "18100", SourceCIDR: "198.51.100.2"},
		// 普通白名单跨过面板端口：默认保护应能合并，收紧管理策略后不能绕过。
		{Enabled: true, Proto: "tcp", PortSpec: "18089-18091"},
	}}
	if _, err := r.Apply(req); err != nil {
		t.Fatal(err)
	}
	verify("first")
	if _, err := r.Confirm(1); err != nil {
		t.Fatalf("有实际命中后确认失败: %v", err)
	}
	if hits := readCounters(tableDump(), len(req.Rules)); hits[0].Packets == 0 || hits[1].Packets == 0 || hits[2].Packets == 0 {
		t.Fatalf("宿主、DNAT 和重叠端口段均应命中: %+v", hits)
	}
	req.Revision = 2
	req.Settings.Panel = firewall.Access{Mode: "internal"}
	req.Rules[0].Proto = "udp"
	if _, err := r.Apply(req); err != nil {
		t.Fatal(err)
	}
	verify("pending")
	if _, err := r.Rollback(); err != nil {
		t.Fatal(err)
	}
	verify("restored")

	req.Revision = 3
	req.Settings.Panel = firewall.Access{Mode: "sources", Sources: "2001:db8:1::2"}
	req.Rules[0].Proto = "tcp"
	if _, err := r.Apply(req); err != nil {
		t.Fatal(err)
	}
	verify("limited")
	// 只缩短本次测试的定时器，不改变生产环境的最小确认窗口。
	rolledBack := make(chan struct{})
	r.mu.Lock()
	r.AfterRollback = func() error { close(rolledBack); return nil }
	r.timer.Reset(time.Second)
	r.mu.Unlock()
	select {
	case <-rolledBack:
	case <-time.After(15 * time.Second):
		t.Fatal("超时回滚未完成")
	}
	verify("restored")
}

func listenTestTCP(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
}

func testConnections(t *testing.T) {
	phase := os.Getenv("ZJP_TEST_FW_PHASE")
	for _, tc := range []struct {
		proto, port string
		allow       bool
	}{
		{"tcp4", "18080", phase != "pending"}, {"tcp4", "18090", phase != "pending" && phase != "limited"},
		{"tcp6", "18090", phase != "pending"},
		{"udp4", "18080", phase == "pending" || phase == "baseline"},
		{"tcp4", "18100", true}, {"tcp4", "18101", phase == "baseline"},
	} {
		const timeout = 750 * time.Millisecond
		host := "198.51.100.1"
		if tc.proto == "tcp6" {
			host = "2001:db8:1::1"
		}
		c, err := net.DialTimeout(tc.proto, net.JoinHostPort(host, tc.port), timeout)
		if err == nil {
			if tc.proto == "udp4" {
				_ = c.SetDeadline(time.Now().Add(timeout))
				buf := []byte{1}
				if _, err = c.Write(buf); err == nil {
					_, err = c.Read(buf)
				}
			}
			_ = c.Close()
		}
		if (err == nil) != tc.allow || (!tc.allow && !os.IsTimeout(err)) {
			t.Errorf("%s %s allow=%t error=%v", tc.proto, tc.port, tc.allow, err)
		}
	}
}
