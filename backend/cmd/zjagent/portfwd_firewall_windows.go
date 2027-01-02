//go:build windows

package main

import (
	"fmt"
	"strconv"
	"strings"

	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/portforward"
)

// pfFirewallGroup 端口转发放行规则的组名：每次全量重建本组规则，避免端口删除后残留。
// 组名/规则名不使用空格，避免 netsh 参数被拆开。
const pfFirewallGroup = "ZJPanelPortForward"

// syncPortForwardFirewall Windows 没有 nftables 的 pf_allow 子链，改用 Windows 防火墙
// 入站规则：只放行真实进入 listening 的监听端口，来源 CIDR 作为 remoteip 过滤。
// Agent 以 LocalSystem 运行，netsh 无需额外提权。
//
// 与 Linux 的语义差异（有意为之）：Windows 防火墙本身决定基线策略，这里只补「放行」
// 面板映射需要的入站口；netsh 失败不阻断数据面（监听已建立），由上层记事件提示。
func syncPortForwardFirewall(rules []portforward.AllowRule) error {
	// 只按组删除，不用 name=all：group 是合法的过滤条件，等价于清空本组旧规则；
	// name=all 依赖 netsh 的通配语义，在部分本地化版本上不生效，旧规则会一直累积。
	_ = pkg.Command("netsh", "advfirewall", "firewall", "delete", "rule",
		"group="+pfFirewallGroup).Run()
	if len(rules) == 0 {
		return nil
	}
	var errs []string
	for _, r := range rules {
		name := fmt.Sprintf("ZJPanel-PF-%s-%s-%d", r.NfProto, strings.ToUpper(r.Proto), r.Port)
		args := []string{
			"advfirewall", "firewall", "add", "rule",
			"name=" + name,
			"dir=in", "action=allow",
			"protocol=" + strings.ToUpper(r.Proto),
			"localport=" + strconv.Itoa(r.Port),
			"profile=any",
			"interfacetype=any",
			"group=" + pfFirewallGroup,
		}
		// 监听地址非通配符时按 localip 收窄：避免放行同端口上的其它网卡地址。
		if r.ListenAddr != "" && r.ListenAddr != "0.0.0.0" && r.ListenAddr != "::" {
			args = append(args, "localip="+r.ListenAddr)
		}
		if len(r.Sources) > 0 {
			args = append(args, "remoteip="+strings.Join(r.Sources, ","))
		}
		if out, err := pkg.Command("netsh", args...).CombinedOutput(); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s %v", name, strings.TrimSpace(string(out)), err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("同步 Windows 防火墙放行规则失败: %s", strings.Join(errs, "；"))
	}
	return nil
}
