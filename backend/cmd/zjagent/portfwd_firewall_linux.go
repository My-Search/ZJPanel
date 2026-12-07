//go:build linux

package main

import (
	"fmt"

	"zjpanel/backend/internal/portforward"
)

// syncPortForwardFirewall Linux 走 nftables pf_allow 子链：只放行真实监听的端口，
// 来源 CIDR 在内核态过滤。
func syncPortForwardFirewall(rules []portforward.AllowRule) error {
	if err := firewallRunner().SyncPFAllow(portforward.PFAllowScript(rules)); err != nil {
		return fmt.Errorf("刷新 pf_allow 失败: %w", err)
	}
	return nil
}
