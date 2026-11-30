//go:build windows

package portforward

import "syscall"

// Windows 走 Go 自身默认的 socket 选项，避免 syscall.SetsockoptInt 的 Handle 签名差异。
func (w *worker) control(network, address string, c syscall.RawConn) error {
	return nil
}
