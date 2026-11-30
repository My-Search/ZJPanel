//go:build !windows

package portforward

import (
	"strings"
	"syscall"
)

func (w *worker) control(network, address string, c syscall.RawConn) error {
	return c.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		if strings.HasSuffix(network, "6") {
			// :: 需要显式双栈；具体 IPv6 地址也保持双栈语义，避免平台差异。
			_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 0)
		}
	})
}
