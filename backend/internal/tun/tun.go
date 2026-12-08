// Package tun 三层隧道网卡（TUN）的跨平台封装。
//
// 为什么需要它：组网的 10.10.0.0/24 要能被宿主机 ping 通，就必须真的有一张
// 三层网卡并注入路由，让内核把发往该网段的 IP 包交给用户态程序。TUN 就是这张网卡。
//
// 三平台实现差异很大，但对外只暴露 Device 接口：
//
//	Linux   /dev/net/tun + TUNSETIFF ioctl，无额外头
//	Windows Wintun 驱动（签名 DLL），共享内存环形缓冲收发
//	macOS   utun control socket（AF_SYSTEM），读写各带 4 字节地址族头
//
// 地址与路由注入不在本包做：调用方（cmd/zjagent/tunnel.go）负责用各平台的
// 命令行工具配置地址与路由，这样能复用现成的 ip/netsh/ifconfig 行为，
// 也避免自己实现 netlink/route socket。
package tun

import (
	"context"
	"fmt"
	"net/netip"
)

// Device 一张已就绪的三层网卡。
//
// ReadPacket 返回的是**纯 IP 包**（不含任何平台私有的地址族头）；
// 各平台实现负责在读写时补/剥这些头。
type Device interface {
	// ReadPacket 读一个 IP 包。返回的 n 是包长度，buf 里 [0,n) 有效。
	// ctx 取消时返回 ctx.Err()：底层是轮询/等事件，必须能被叫停，
	// 否则关隧道时这条 goroutine 会一直卡在无包可读的等待里。
	ReadPacket(ctx context.Context, buf []byte) (int, error)
	// WritePacket 写一个 IP 包（按首字节的高 4 位判断 IPv4/IPv6）。
	WritePacket(pkt []byte) error
	// Name 网卡名（Linux zj0 / Windows ZJPanel / macOS utunN）。
	Name() string
	// Close 关闭设备。Linux/macOS 关闭后网卡随之消失；Windows 适配器会保留。
	Close() error
}

// Config 打开设备的参数。
type Config struct {
	// Name 期望的网卡名。Linux/Windows 用它命名；macOS 必须是 utunN 形式，
	// 留空则由内核分配（实际名字通过 Device.Name() 取）。
	Name string
	// Addr 本机在该网卡上的地址（如 10.10.0.2/24）。
	Addr netip.Prefix
	// MTU 链路 MTU。隧道封装会占用额外字节，取 1420 是 IPv4 over TCP 的稳妥值。
	MTU int
}

// DefaultMTU 默认 MTU。1420 = 1500 - 20(IP) - 60(TCP+TLS 余量)，
// 避免底层链路分片；再大的包会被内核按 MTU 分片或由上层 MSS 钳制。
const DefaultMTU = 1420

// ErrUnsupported 当前平台/权限不支持 TUN。
var ErrUnsupported = fmt.Errorf("当前平台不支持 TUN 隧道")

// normalizeMTU 兜底非法 MTU：过小会让 TLS 握手都放不下，过大则易被底层分片。
func normalizeMTU(mtu int) int {
	if mtu < 576 {
		return DefaultMTU
	}
	if mtu > 9000 {
		return 9000
	}
	return mtu
}
