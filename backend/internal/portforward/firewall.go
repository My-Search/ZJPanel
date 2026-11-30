package portforward

import (
	"fmt"
	"strings"
)

// NftExpr 生成单条 nftables 表达式。必须带 meta nfproto，确保 IPv4/IPv6
// 双栈规则不会互相串门；具体监听地址还要带 daddr，避免放行同端口其他地址。
func (r AllowRule) NftExpr() string {
	var parts []string
	parts = append(parts, "meta nfproto "+r.NfProto)
	if r.ListenAddr != "" && r.ListenAddr != "0.0.0.0" && r.ListenAddr != "::" {
		if r.NfProto == "ipv4" {
			parts = append(parts, "ip daddr "+r.ListenAddr)
		} else {
			parts = append(parts, "ip6 daddr "+r.ListenAddr)
		}
	}
	if len(r.Sources) > 0 {
		key := "ip saddr"
		if r.NfProto == "ipv6" {
			key = "ip6 saddr"
		}
		parts = append(parts, key+" { "+strings.Join(r.Sources, ", ")+" }")
	}
	parts = append(parts, r.Proto+" dport "+fmt.Sprintf("%d", r.Port))
	parts = append(parts, "accept")
	return strings.Join(parts, " ")
}

// PFAllowScript 生成仅刷新 pf_allow 子链的 nft 脚本。
// 不重建整张 inet zjpanel 表，因此不会触发 deadman 回滚。
func PFAllowScript(rules []AllowRule) string {
	var b strings.Builder
	b.WriteString("flush chain inet zjpanel pf_allow\n")
	for _, r := range rules {
		b.WriteString("add rule inet zjpanel pf_allow ")
		b.WriteString(r.NftExpr())
		b.WriteString("\n")
	}
	return b.String()
}
