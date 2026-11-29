package main

import (
	"os"
	"strings"
	"testing"

	fwmodel "zjpanel/backend/internal/firewall"
)

// TestFirewallManagedLifecycle 是唯一需要真实 netfilter 的集成测试：
// 仅在 Linux + root/NET_ADMIN + ZJ_TEST_NFT=1 时运行，验证 apply/confirm/rollback/
// 动态封禁保留/panic 的完整链路。CI 默认跳过。
func TestFirewallManagedLifecycle(t *testing.T) {
	if os.Getenv("ZJ_TEST_NFT") != "1" {
		t.Skip("设置 ZJ_TEST_NFT=1 且在具备 NET_ADMIN 的 Linux 环境运行")
	}
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.Remove(fwStatePath)
	_ = os.Remove(fwPrevPath)
	_ = deleteFirewallTable()
	t.Cleanup(func() {
		stopFWTimer()
		_ = deleteFirewallTable()
		_ = os.Remove(fwStatePath)
		_ = os.Remove(fwPrevPath)
	})

	apply := func(rev int64, rules []fwmodel.Rule) (bool, string) {
		return firewallApplyCmd(map[string]any{
			"revision": rev,
			"policy": fwmodel.Policy{
				Mode: fwmodel.ModeManaged, DefaultInput: fwmodel.ActionDrop,
				DeadmanSeconds: 300, AllowPrivate: true,
			},
			"rules": rules, "panelPort": 9000, "allowConflict": true,
		})
	}

	ok, out := apply(1, []fwmodel.Rule{
		{ID: 1, Direction: fwmodel.DirInput, Action: fwmodel.ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true},
	})
	if !ok {
		t.Fatalf("apply 失败: %s", out)
	}
	dump, err := nftRun("list", "table", "inet", zjTable)
	if err != nil {
		t.Fatalf("读取表失败: %v", err)
	}
	for _, want := range []string{"policy drop;", "tcp dport 80 accept", "tcp dport { 22, 9000 } accept", "172.16.0.0/12"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("表内容缺少 %q:\n%s", want, dump)
		}
	}
	if st := loadFWState(); st == nil || st.Status != "pending" {
		t.Fatalf("应用后应为 pending: %+v", st)
	}

	if ok, out := firewallConfirmCmd(map[string]any{"revision": 1}); !ok {
		t.Fatalf("confirm 失败: %s", out)
	}
	if st := loadFWState(); st == nil || st.Status != "confirmed" {
		t.Fatalf("确认后应为 confirmed: %+v", st)
	}

	// 第二次应用新增 3306 封禁；回滚后应恢复第一版（不含 3306）。
	ok, out = apply(2, []fwmodel.Rule{
		{ID: 1, Direction: fwmodel.DirInput, Action: fwmodel.ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true},
		{ID: 2, Direction: fwmodel.DirInput, Action: fwmodel.ActionDrop, Proto: "tcp", PortLo: 3306, Enabled: true},
	})
	if !ok {
		t.Fatalf("第二次 apply 失败: %s", out)
	}
	if ok, out := firewallRollbackCmd(nil); !ok {
		t.Fatalf("rollback 失败: %s", out)
	}
	dump, _ = nftRun("list", "table", "inet", zjTable)
	if strings.Contains(dump, "3306") {
		t.Fatalf("回滚后不应保留 3306:\n%s", dump)
	}

	// 动态封禁在规则集重建时必须保留。
	if ok, out := banIP(map[string]any{"ip": "198.51.100.7", "seconds": 120}); !ok {
		t.Fatalf("ban 失败: %s", out)
	}
	ok, out = apply(3, []fwmodel.Rule{
		{ID: 1, Direction: fwmodel.DirInput, Action: fwmodel.ActionAccept, Proto: "tcp", PortLo: 80, Enabled: true},
	})
	if !ok {
		t.Fatalf("第三次 apply 失败: %s", out)
	}
	set, _ := nftRun("list", "set", "inet", zjTable, "banned")
	if !strings.Contains(set, "198.51.100.7") {
		t.Fatalf("规则集重建后动态封禁丢失:\n%s", set)
	}
	if ok, out := firewallConfirmCmd(map[string]any{"revision": 3}); !ok {
		t.Fatalf("确认第三版失败: %s", out)
	}

	// 模拟重启：nft 规则清空后，Agent 启动应先恢复已确认规则。
	_ = deleteFirewallTable()
	restoreFirewallOnBoot()
	dump, _ = nftRun("list", "table", "inet", zjTable)
	if !strings.Contains(dump, "tcp dport 80 accept") {
		t.Fatalf("开机恢复失败:\n%s", dump)
	}

	// 模拟重启时存在未确认变更：必须回滚而不是带着 pending 规则启动。
	if ok, out := apply(4, []fwmodel.Rule{
		{ID: 1, Direction: fwmodel.DirInput, Action: fwmodel.ActionAccept, Proto: "tcp", PortLo: 8081, Enabled: true},
	}); !ok {
		t.Fatalf("第四版 apply 失败: %s", out)
	}
	_ = deleteFirewallTable()
	restoreFirewallOnBoot()
	if st := loadFWState(); st == nil || st.Status != "rolled_back" {
		t.Fatalf("重启后未确认变更应回滚: %+v", st)
	}

	if ok, out := firewallPanicCmd(nil); !ok {
		t.Fatalf("panic 失败: %s", out)
	}
	if _, err := nftRun("list", "table", "inet", zjTable); err == nil {
		t.Fatal("panic 后 inet zjpanel 应已删除")
	}
}
