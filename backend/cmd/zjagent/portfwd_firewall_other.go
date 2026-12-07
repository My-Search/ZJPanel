//go:build !linux && !windows

package main

import "zjpanel/backend/internal/portforward"

// syncPortForwardFirewall 其它平台（macOS 等）没有与 nftables 等价的本机放行接口：
// 监听本身可用，是否需要放行由系统防火墙/用户自行决定。
func syncPortForwardFirewall(_ []portforward.AllowRule) error { return nil }
