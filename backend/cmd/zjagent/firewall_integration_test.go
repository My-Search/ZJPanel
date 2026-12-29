package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	fwmodel "zjpanel/backend/internal/firewall"
)

// TestFirewallManagedLifecycle 是唯一需要真实 netfilter 的集成测试：
// 仅在 Linux + root/NET_ADMIN + ZJ_TEST_NFT=1 时运行，验证 apply/confirm/rollback/
// 动态封禁保留/reboot 恢复/panic 的完整链路。CI 默认跳过。
func TestFirewallManagedLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ZJ_TEST_NFT") != "1" {
		t.Skip("设置 ZJ_TEST_NFT=1 且在具备 NET_ADMIN 的 Linux 环境运行")
	}
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.Remove(fwStatePath)
	_, _ = nftRun("delete", "table", "inet", zjTable)
	t.Cleanup(func() {
		_, _ = nftRun("delete", "table", "inet", zjTable)
		_ = os.Remove(fwStatePath)
	})

	status := func() map[string]any {
		var st map[string]any
		if err := json.Unmarshal([]byte(firewallStatusJSON()), &st); err != nil {
			t.Fatalf("解析状态失败: %v", err)
		}
		return st
	}
	managed := func() map[string]any {
		m, _ := status()["managed"].(map[string]any)
		return m
	}
	apply := func(rev int64, rules []fwmodel.Rule) (bool, string) {
		return firewallApplyCmd(map[string]any{
			"revision": rev, "enabled": true, "confirmTimeoutSec": 300,
			"rules": rules, "panelPort": 9000, "localMode": true,
			"force": true, "allowConflict": true,
		})
	}

	ok, out := apply(1, []fwmodel.Rule{
		{ID: 1, Proto: "tcp", PortSpec: "80", Enabled: true},
	})
	if !ok {
		t.Fatalf("apply 失败: %s", out)
	}
	dump, err := nftRun("list", "table", "inet", zjTable)
	if err != nil {
		t.Fatalf("读取表失败: %v", err)
	}
	for _, want := range []string{"policy drop;", "tcp dport @allow_tcp accept", "set allow_tcp", "172.16.0.0/12"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("表内容缺少 %q:\n%s", want, dump)
		}
	}
	if st := managed(); st["status"] != fwmodel.StatusPending || st["protectedKnown"] != true || st["protocolScoped"] != true {
		t.Fatalf("应用后应为 pending_confirm，并记录协议约束和自动保护端口: %+v", st)
	}

	if ok, out := firewallConfirmCmd(map[string]any{"revision": 1}); !ok {
		t.Fatalf("confirm 失败: %s", out)
	}
	if st := managed(); st["status"] != fwmodel.StatusActive {
		t.Fatalf("确认后应为 active: %+v", st)
	}
	if status()["drift"] == true {
		raw, _ := os.ReadFile(fwStatePath)
		var state struct {
			Pending struct {
				Script string `json:"script"`
			} `json:"pending"`
			Active struct {
				Script string `json:"script"`
			} `json:"active"`
		}
		_ = json.Unmarshal(raw, &state)
		script := state.Active.Script
		if state.Pending.Script != "" {
			script = state.Pending.Script
		}
		dump, _ := nftRun("list", "table", "inet", zjTable)
		t.Fatalf("刚应用并确认的表不应判定为漂移\n--- expected ---\n%s\n--- dump ---\n%s", script, dump)
	}

	// 第二次应用新增 8081；回滚后应恢复第一版（不含 8081）。
	ok, out = apply(2, []fwmodel.Rule{
		{ID: 1, Proto: "tcp", PortSpec: "80", Enabled: true},
		{ID: 2, Proto: "tcp", PortSpec: "8081", Enabled: true},
	})
	if !ok {
		t.Fatalf("第二次 apply 失败: %s", out)
	}
	if ok, out := firewallRollbackCmd(nil); !ok {
		t.Fatalf("rollback 失败: %s", out)
	}
	dump, _ = nftRun("list", "table", "inet", zjTable)
	if strings.Contains(dump, "8081") {
		t.Fatalf("回滚后不应保留 8081:\n%s", dump)
	}
	if st := managed(); st["status"] != fwmodel.StatusRolledBack {
		t.Fatalf("回滚后应为 rolled_back: %+v", st)
	}

	// 动态封禁在规则集重建时必须保留。
	if ok, out := banIP(map[string]any{"ip": "198.51.100.7", "seconds": 120}); !ok {
		t.Fatalf("ban 失败: %s", out)
	}
	ok, out = apply(3, []fwmodel.Rule{
		{ID: 1, Proto: "tcp", PortSpec: "80", Enabled: true},
	})
	if !ok {
		t.Fatalf("第三次 apply 失败: %s", out)
	}
	set, _ := nftRun("list", "set", "inet", zjTable, "ban_v4")
	if !strings.Contains(set, "198.51.100.7") {
		t.Fatalf("规则集重建后动态封禁丢失:\n%s", set)
	}
	if ok, out := firewallConfirmCmd(map[string]any{"revision": 3}); !ok {
		t.Fatalf("确认第三版失败: %s", out)
	}

	// 模拟重启：nft 规则清空后，Agent 启动应恢复已确认规则。
	_, _ = nftRun("delete", "table", "inet", zjTable)
	restoreFirewallOnBoot()
	dump, _ = nftRun("list", "table", "inet", zjTable)
	if !strings.Contains(dump, "tcp dport @allow_tcp accept") {
		t.Fatalf("开机恢复失败:\n%s", dump)
	}

	// 模拟重启时存在未确认变更：必须回到上一份已确认规则，而不是带着 pending 规则启动。
	if ok, out := apply(4, []fwmodel.Rule{
		{ID: 1, Proto: "tcp", PortSpec: "8082", Enabled: true},
	}); !ok {
		t.Fatalf("第四版 apply 失败: %s", out)
	}
	_, _ = nftRun("delete", "table", "inet", zjTable)
	restoreFirewallOnBoot()
	dump, _ = nftRun("list", "table", "inet", zjTable)
	if strings.Contains(dump, "8082") {
		t.Fatalf("重启后未确认的 8082 不应残留:\n%s", dump)
	}
	if st := managed(); st["status"] != fwmodel.StatusRolledBack || st["appliedRevision"] != float64(3) || st["enabled"] != true {
		t.Fatalf("重启回滚应明确标记 rolled_back，仍由已确认版本 3 执行: %+v", st)
	}

	// panic 应急停用：表保留但只剩动态封禁，公网恢复放行。
	if ok, out := firewallPanicCmd(nil); !ok {
		t.Fatalf("panic 失败: %s", out)
	}
	dump, err = nftRun("list", "table", "inet", zjTable)
	if err != nil {
		t.Fatalf("panic 后应保留仅含封禁集合的表: %v", err)
	}
	if !strings.Contains(dump, "policy accept;") || strings.Contains(dump, "allow_tcp") {
		t.Fatalf("panic 后应为 accept 且无端口白名单:\n%s", dump)
	}
}

// TestMultiSourceDrift 验证多来源（IPv4 + IPv6、相邻 CIDR）在 nft 合并区间后
// 不会被误判为漂移：漂移基线取应用后的真实内核 dump，而不是生成脚本。
func TestMultiSourceDrift(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ZJ_TEST_NFT") != "1" {
		t.Skip("设置 ZJ_TEST_NFT=1 且在具备 NET_ADMIN 的 Linux 环境运行")
	}
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.Remove(fwStatePath)
	_, _ = nftRun("delete", "table", "inet", zjTable)
	t.Cleanup(func() {
		_, _ = nftRun("delete", "table", "inet", zjTable)
		_ = os.Remove(fwStatePath)
	})

	src := `allow 173.245.48.0/20;
allow 103.21.244.0/22;
allow 103.22.200.0/22;
allow 103.31.4.0/22;
allow 141.101.64.0/18;
allow 108.162.192.0/18;
allow 190.93.240.0/20;
allow 188.114.96.0/20;
allow 197.234.240.0/22;
allow 198.41.128.0/17;
allow 162.158.0.0/15;
allow 104.16.0.0/13;
allow 104.24.0.0/14;
allow 172.64.0.0/13;
allow 131.0.72.0/22;
# IPv6
allow 2400:cb00::/32;
allow 2606:4700::/32;
allow 2803:f800::/32;
allow 2405:b500::/32;
allow 2405:8100::/32;
allow 2a06:98c0::/29;
allow 2c0f:f248::/32;`
	if ok, out := firewallApplyCmd(map[string]any{
		"revision": 1, "enabled": true, "confirmTimeoutSec": 300,
		"rules":     []fwmodel.Rule{{ID: 1, Proto: "both", PortSpec: "2096", SourceCIDR: src, Enabled: true, Comment: "CF only"}},
		"panelPort": 9000, "localMode": true, "force": true, "allowConflict": true,
	}); !ok {
		t.Fatalf("多来源 apply 失败: %s", out)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(firewallStatusJSON()), &st); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if st["drift"] == true {
		t.Fatalf("多来源规则应用后不应误报漂移: %+v", st)
	}
	if ok, out := firewallConfirmCmd(map[string]any{"revision": 1}); !ok {
		t.Fatalf("confirm 失败: %s", out)
	}
	if err := json.Unmarshal([]byte(firewallStatusJSON()), &st); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if st["drift"] == true {
		t.Fatalf("确认后不应误报漂移: %+v", st)
	}
	dump, _ := nftRun("list", "table", "inet", zjTable)
	if !strings.Contains(dump, "ip6 saddr") || !strings.Contains(dump, "2096") {
		t.Fatalf("多来源规则未正确落表:\n%s", dump)
	}
}

// TestBanAndUnban 验证动态封禁从 nft 集合添加、读取剩余时间并在解封后真正移除。
func TestBanAndUnban(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ZJ_TEST_NFT") != "1" {
		t.Skip("设置 ZJ_TEST_NFT=1 且在具备 NET_ADMIN 的 Linux 环境运行")
	}
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.Remove(fwStatePath)
	_, _ = nftRun("delete", "table", "inet", zjTable)
	t.Cleanup(func() {
		_, _ = nftRun("delete", "table", "inet", zjTable)
		_ = os.Remove(fwStatePath)
	})

	bans := func() []any {
		var st map[string]any
		if err := json.Unmarshal([]byte(firewallStatusJSON()), &st); err != nil {
			t.Fatalf("解析状态失败: %v", err)
		}
		b, _ := st["bans"].([]any)
		return b
	}
	if msg, err := firewallRunner().AddBan("2.2.2.2", 3600); err != nil {
		t.Fatalf("封禁失败: %v: %s", err, msg)
	}
	items := bans()
	if len(items) != 1 {
		t.Fatalf("封禁后列表不符: %+v", items)
	}
	item, _ := items[0].(map[string]any)
	if item["ip"] != "2.2.2.2" {
		t.Fatalf("封禁后 IP 不符: %+v", item)
	}
	if _, ok := item["expires"]; !ok {
		t.Fatalf("应解析出剩余时间: %+v", item)
	}
	if msg, err := firewallRunner().RemoveBan("2.2.2.2"); err != nil {
		t.Fatalf("解封失败: %v: %s", err, msg)
	}
	if items := bans(); len(items) != 0 {
		t.Fatalf("解封后仍留在集合中: %+v", items)
	}
	// 已经不在集合中时解封应幂等成功。
	if _, err := firewallRunner().RemoveBan("2.2.2.2"); err != nil {
		t.Fatalf("重复解封应幂等: %v", err)
	}
}

// TestLegacyBanTableUpgrade 覆盖 v1.0.64 -> v1.0.65 的升级窗口：
// 旧表只有 banned 集合且新执行器无状态文件时，封禁不能触发重建把旧规则放开；
// 面板首次 apply 重建新表时，旧 banned 中的 IP 必须无损迁移到 ban_v4。
func TestLegacyBanTableUpgrade(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ZJ_TEST_NFT") != "1" {
		t.Skip("设置 ZJ_TEST_NFT=1 且在具备 NET_ADMIN 的 Linux 环境运行")
	}
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.Remove(fwStatePath)
	_, _ = nftRun("delete", "table", "inet", zjTable)
	t.Cleanup(func() {
		_, _ = nftRun("delete", "table", "inet", zjTable)
		_ = os.Remove(fwStatePath)
	})

	// 构造旧版 managed 表：banned 集合 + 放行 8080 + 公网默认拒绝。
	legacy := `table inet zjpanel {
  set banned { type ipv4_addr; flags timeout; }
  chain input {
    type filter hook input priority filter; policy drop;
    ip saddr @banned drop
    tcp dport 8080 accept
  }
}
`
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(legacy)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构造旧表失败: %s", out)
	}

	// 升级后首个封禁请求：应写入旧 banned，且不得重建表（8080 规则必须还在）。
	if ok, out := banIP(map[string]any{"ip": "203.0.113.9", "seconds": 120}); !ok {
		t.Fatalf("旧表封禁失败: %s", out)
	}
	dump, _ := nftRun("list", "table", "inet", zjTable)
	if !strings.Contains(dump, "tcp dport 8080 accept") {
		t.Fatalf("封禁不应在升级窗口重建表、放开旧规则:\n%s", dump)
	}

	// 面板首次 apply：重建新表，旧 banned 中的 IP 迁入 ban_v4。
	if ok, out := firewallApplyCmd(map[string]any{
		"revision": 1, "enabled": true, "confirmTimeoutSec": 300,
		"rules":     []fwmodel.Rule{{ID: 1, Proto: "tcp", PortSpec: "80", Enabled: true}},
		"panelPort": 9000, "localMode": true, "force": true, "allowConflict": true,
	}); !ok {
		t.Fatalf("升级后首次 apply 失败: %s", out)
	}
	set, err := nftRun("list", "set", "inet", zjTable, "ban_v4")
	if err != nil || !strings.Contains(set, "203.0.113.9") {
		t.Fatalf("旧 banned 未迁移到 ban_v4: err=%v\n%s", err, set)
	}
	dump, _ = nftRun("list", "table", "inet", zjTable)
	if strings.Contains(dump, "8080") {
		t.Fatalf("新表不应残留旧版 8080 规则:\n%s", dump)
	}
}
