package runner

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	fwmodel "zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/portforward"
)

func TestParseTTL(t *testing.T) {
	cases := map[string]int{
		"3599s":       3599,
		"59m58s994ms": 3598,
		"1h2m3s":      3723,
		"2d":          172800,
		"500ms":       1,
		"":            1,
		"1us":         1,
	}
	for in, want := range cases {
		if got := parseTTL(in); got != want {
			t.Errorf("parseTTL(%q)=%d, want %d", in, got, want)
		}
	}
}

func TestParseSetElements(t *testing.T) {
	text := `table inet zjpanel {
	set ban_v4 {
		type ipv4_addr
		flags interval, timeout
		elements = { 203.0.113.9 expires 59m58s994ms, 198.51.100.7 expires 2h }
	}
}`
	got := parseSetElements(text)
	if len(got) != 2 {
		t.Fatalf("应解析出 2 个元素，实际 %d: %+v", len(got), got)
	}
	if got[0].IP != "203.0.113.9" || got[0].Seconds < 3598 || got[0].Seconds > 3599 {
		t.Fatalf("第一项解析错误: %+v", got[0])
	}
	if got[1].IP != "198.51.100.7" || got[1].Seconds != 7200 {
		t.Fatalf("第二项解析错误: %+v", got[1])
	}
	// nft dump 对带 timeout 的元素会同时打印 timeout 配置值和 expires 剩余值。
	withTimeout := `set ban_v4 {
		type ipv4_addr
		flags interval, timeout
		elements = { 2.2.2.2 timeout 1h expires 59m58s }
	}`
	got = parseSetElements(withTimeout)
	if len(got) != 1 || got[0].Seconds != 3598 {
		t.Fatalf("timeout/expires 元素应取 expires 剩余时间: %+v", got)
	}
	v6 := `set ban_v6 {
		type ipv6_addr
		flags interval, timeout
		elements = { 2001:db8::1 expires 30m }
	}`
	got = parseSetElements(v6)
	if len(got) != 1 || got[0].IP != "2001:db8::1" || got[0].Seconds != 1800 {
		t.Fatalf("IPv6 项解析错误: %+v", got)
	}
	if parseSetElements("set ban_v4 {\n\ttype ipv4_addr\n}") != nil {
		t.Fatal("没有 elements 时应返回 nil")
	}
}

func TestNormalizeIgnoresBanElementsOnly(t *testing.T) {
	res, err := fwmodel.Generate(fwmodel.Policy{Enabled: true},
		[]fwmodel.Rule{{ID: 1, Proto: "tcp", PortSpec: "80", Enabled: true}},
		fwmodel.Options{PanelPort: 9000, IncludePanelPort: true, SSHPorts: []int{22}})
	if err != nil {
		t.Fatal(err)
	}
	base := res.Script
	withBans := strings.Replace(base,
		"\tset ban_v4 {\n\t\ttype ipv4_addr\n\t\tflags interval, timeout\n\t}",
		"\tset ban_v4 {\n\t\ttype ipv4_addr\n\t\tflags interval, timeout\n\t\telements = { 5.6.7.8 expires 59m58s994ms }\n\t}", 1)
	if withBans == base {
		t.Fatal("测试脚本未能注入封禁元素")
	}
	if structuralHash(base) != structuralHash(withBans) {
		t.Fatal("动态封禁元素不应影响结构哈希")
	}
	if structuralHash(base) == structuralHash(strings.Replace(base, "22, 80", "22, 81", 1)) {
		t.Fatal("端口白名单变化必须改变结构哈希")
	}
	if structuralHash(base) == structuralHash(strings.Replace(base, "policy drop", "policy accept", 1)) {
		t.Fatal("默认策略变化必须改变结构哈希")
	}
}

func TestNftInputDropConflict(t *testing.T) {
	// 自己的表、forward 默认拒绝都不算冲突（Docker 常把 FORWARD 设成 DROP）。
	if ok, _ := nftInputDropConflict(`table inet zjpanel {
	chain input {
		type filter hook input priority filter; policy drop;
	}
}`); ok {
		t.Fatal("面板自有表不应视为冲突")
	}
	if ok, _ := nftInputDropConflict(`table ip filter {
	chain FORWARD {
		type filter hook forward priority 0; policy drop;
	}
}`); ok {
		t.Fatal("forward 默认拒绝不应视为冲突")
	}
	if ok, detail := nftInputDropConflict(`table ip filter {
	chain INPUT {
		type filter hook input priority 0; policy drop;
	}
}`); !ok || !strings.Contains(detail, "INPUT") {
		t.Fatalf("input 默认拒绝应视为冲突: %v %q", ok, detail)
	}
}

func TestNormalizeNftDumpEquivalence(t *testing.T) {
	// nft 1.0.2 的真实 dump 与生成脚本存在等价的文本差异：
	// flags 逗号后空格、priority filter - 5、ipv6-icmp、ICMP type 集合重排、封禁集合运行时元素。
	expected := `table inet zjpanel {
	set ban_v4 {
		type ipv4_addr
		flags interval, timeout
	}
	set allow_tcp {
		type inet_service
		flags interval
		elements = { 22, 80, 9000 }
	}
	chain input {
		type filter hook input priority filter; policy drop;
		ip protocol icmp icmp type { echo-request, destination-unreachable, time-exceeded } accept
		ip6 nexthdr icmpv6 icmpv6 type { destination-unreachable, echo-request, packet-too-big, nd-router-advert } accept
		ip saddr 203.0.113.9/32 tcp dport 443 accept comment "single ip"
	}
	chain forward {
		type filter hook forward priority -5; policy drop;
	}
}`
	dump := `table inet zjpanel {
	set ban_v4 {
		type ipv4_addr
		flags interval,timeout
		elements = { 203.0.113.9 expires 59m58s994ms }
	}
	set allow_tcp {
		type inet_service
		flags interval
		elements = { 22, 80, 9000 }
	}
	chain input {
		type filter hook input priority filter; policy drop;
		ip protocol icmp icmp type { destination-unreachable, echo-request, time-exceeded } accept
		ip6 nexthdr ipv6-icmp icmpv6 type { destination-unreachable, echo-request, nd-router-advert, packet-too-big } accept
		ip saddr 203.0.113.9 tcp dport 443 accept comment "single ip"
	}
	chain forward {
		type filter hook forward priority filter - 5; policy drop;
	}
}`
	if structuralHash(expected) != structuralHash(dump) {
		t.Fatalf("等价 dump 归一后哈希应一致\n--- expected ---\n%s\n--- dump ---\n%s",
			normalizeForCompare(expected), normalizeForCompare(dump))
	}
}

func TestAddBanRejectsInvalidIP(t *testing.T) {
	// 参数校验先于任何 nft 调用，因此无需真实 netfilter。
	r := New(t.TempDir() + "/fw.json")
	if _, err := r.AddBan("not-an-ip", 120); err == nil || !strings.Contains(err.Error(), "合法 IP") {
		t.Fatalf("非法 IP 应被拒绝，实际 %v", err)
	}
	if _, err := r.RemoveBan("999.1.1.1"); err == nil || !strings.Contains(err.Error(), "合法 IP") {
		t.Fatalf("非法解封参数应被拒绝，实际 %v", err)
	}
}

// TestStatusUsesSnapshotProtectedPorts 验证状态页用应用时的保护端口快照，
// 而不是运行时重新探测 SSH 得到的集合（两者可能不一致，会误导排查）。
func TestStatusUsesSnapshotProtectedPorts(t *testing.T) {
	dir := t.TempDir()
	r := New(dir + "/fw.json")
	r.saveLocked(&State{
		Revision: 3, Status: fwmodel.StatusActive,
		Active: &Snapshot{
			Enabled: true, PanelPort: 9000, Hash: "h",
			Script:            "table inet zjpanel {}",
			ProtectedTCPPorts: []int{22, 2222},
		},
	})
	st := r.Status(StatusOpts{})
	managed, _ := st["managed"].(map[string]any)
	ports, _ := managed["protectedTcpPorts"].([]any)
	found := false
	for _, p := range ports {
		if int(p.(float64)) == 2222 {
			found = true
		}
	}
	if !found || managed["protectedKnown"] != true {
		t.Fatalf("应使用快照里的保护端口（含 2222），实际 %v", ports)
	}
}

// TestStatusProtectedPortsFallback 旧状态文件没有快照字段时必须回退到当前探测。
func TestStatusProtectedPortsFallback(t *testing.T) {
	dir := t.TempDir()
	r := New(dir + "/fw.json")
	r.saveLocked(&State{
		Revision: 1, Status: fwmodel.StatusActive,
		Active: &Snapshot{Enabled: true, PanelPort: 9000, Hash: "h", Script: "table inet zjpanel {}"},
	})
	st := r.Status(StatusOpts{})
	managed, _ := st["managed"].(map[string]any)
	ports, _ := managed["protectedTcpPorts"].([]any)
	if len(ports) == 0 {
		t.Fatal("没有快照字段时仍应回退到当前 SSH 探测（至少 22）")
	}
}

func TestConfirmRequiresMatchingSnapshot(t *testing.T) {
	r := New(t.TempDir() + "/fw.json")
	res, err := fwmodel.Generate(fwmodel.Policy{Enabled: true}, nil, fwmodel.Options{})
	if err != nil {
		t.Fatal(err)
	}
	snap := &Snapshot{Enabled: true, Hash: res.Hash, Script: res.Script, KernelHash: structuralHash(res.Script)}
	if !snap.matchesKernel(res.Script) || snap.matchesKernel("") || snap.matchesKernel(strings.Replace(res.Script, "policy drop", "policy accept", 1)) {
		t.Fatal("必须拒绝缺失或与基线不一致的表")
	}
	st := &State{Revision: 2, AppliedRevision: 1, Status: fwmodel.StatusActive, Active: snap}
	if err := r.saveLocked(st); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Confirm(2); err == nil {
		t.Fatal("不能确认已自动回滚的版本")
	}
	st.Status, st.Pending = fwmodel.StatusPending, snap
	if err := r.saveLocked(st); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ConfirmHash(2, "wrong"); err == nil {
		t.Fatal("不能确认不匹配的规则哈希")
	}
	if got := r.loadLocked(); got.Pending == nil || got.AppliedRevision != 1 || got.Status != fwmodel.StatusPending {
		t.Fatal("校验失败不能取消回滚")
	}
}

func TestCountRules(t *testing.T) {
	dump := `table inet zjpanel {
	set allow_tcp {
		type inet_service
		elements = { 22, 80 }
	}
	chain input {
		type filter hook input priority filter; policy drop;
		iifname "lo" accept
		ip saddr @ban_v4 drop
	}
}`
	if n := countRules(dump); n < 2 {
		t.Fatalf("规则计数应包含 accept/drop 行，实际 %d", n)
	}
}

func TestPFAllowPatchScript(t *testing.T) {
	const base = "flush chain inet zjpanel pf_allow\nadd rule inet zjpanel pf_allow meta nfproto ipv4 tcp dport 8080 accept\n"
	if got := pfAllowPatchScript(true, true, base); got != base {
		t.Fatalf("链和跳转都存在时不应改写脚本: %q", got)
	}
	got := pfAllowPatchScript(false, false, base)
	if !strings.Contains(got, "add chain inet zjpanel pf_allow") {
		t.Fatalf("缺链时应补建: %q", got)
	}
	if !strings.Contains(got, "add rule inet zjpanel input jump pf_allow") {
		t.Fatalf("缺跳转时应补规则: %q", got)
	}
	if !strings.HasSuffix(got, base) {
		t.Fatalf("补丁必须排在业务刷新之前: %q", got)
	}
	got = pfAllowPatchScript(true, false, base)
	if strings.Contains(got, "add chain") || !strings.Contains(got, "jump pf_allow") {
		t.Fatalf("只缺跳转时补丁不正确: %q", got)
	}
}

// TestSyncPFAllowRealNft 在真实内核验证 pf_allow 语法、自动补链与哈希排除。
// 需要 root/NET_ADMIN（例如 docker run --privileged）并设置 ZJ_TEST_NFT=1：
//
//	docker run --rm --privileged -e ZJ_TEST_NFT=1 ... golang:alpine \
//	  sh -c "apk add nftables && go test ./internal/firewall/runner -run RealNft -v"
func TestSyncPFAllowRealNft(t *testing.T) {
	if os.Getenv("ZJ_TEST_NFT") != "1" {
		t.Skip("未设置 ZJ_TEST_NFT=1，跳过真实 nft 集成测试")
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("容器内未安装 nftables")
	}
	runNft := func(script string) string {
		t.Helper()
		name := t.TempDir() + "/fw.nft"
		if err := os.WriteFile(name, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("nft", "-f", name).CombinedOutput()
		if err != nil {
			t.Fatalf("nft 执行失败: %v\n%s", err, out)
		}
		return string(out)
	}
	if out, err := nftRun("list", "tables"); err != nil || out != "" {
		t.Fatal("需要空白且有 NET_ADMIN 的测试网络空间")
	}
	t.Cleanup(func() { _ = deleteTable() })

	// 1. 正常路径：整表生成 → pf_allow 局部刷新 → 动态规则不出现在比对哈希里。
	res, err := fwmodel.Generate(fwmodel.Policy{Enabled: true}, nil, fwmodel.Options{PanelPort: 9000})
	if err != nil {
		t.Fatal(err)
	}
	runNft(res.Script)
	rules := []portforward.AllowRule{
		{NfProto: "ipv4", Proto: "tcp", ListenAddr: "0.0.0.0", Port: 18080, Sources: []string{"10.0.0.0/8"}},
		{NfProto: "ipv4", Proto: "udp", ListenAddr: "::", Port: 18080},
	}
	status := map[string]any{"forwardChain": []string{}}
	if err := RefreshForwardChain(status, func() error { return SyncPFAllow(portforward.PFAllowScript(rules)) }); err != nil {
		t.Fatal(err)
	}
	if got, _ := status["forwardChain"].([]string); len(got) != 2 || !strings.Contains(got[0], "tcp dport 18080 accept") {
		t.Fatalf("补链后的回执应与内核一致: %v", got)
	}
	out, err := nftRun("list", "chain", "inet", tableName, "pf_allow")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tcp dport 18080 accept") || !strings.Contains(out, "10.0.0.0/8") {
		t.Fatalf("pf_allow 未写入内核: %s", out)
	}
	dump, err := nftRun("list", "table", "inet", tableName)
	if err != nil {
		t.Fatal(err)
	}
	if structuralHash(dump) != structuralHash(res.Script) {
		t.Fatal("pf_allow 动态规则不应改变结构哈希（会导致漂移误报）")
	}

	// 2. 旧表升级路径：表存在但没有 pf_allow 链/跳转，局部刷新必须能补齐。
	_ = deleteTable()
	runNft(`table inet zjpanel {
	chain input {
		type filter hook input priority filter; policy accept;
	}
}`)
	if err := SyncPFAllow(portforward.PFAllowScript(rules[:1])); err != nil {
		t.Fatalf("旧表补链失败: %v", err)
	}
	out, err = nftRun("list", "chain", "inet", tableName, "input")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "jump pf_allow") {
		t.Fatalf("旧表未补上 input 跳转: %s", out)
	}
}
