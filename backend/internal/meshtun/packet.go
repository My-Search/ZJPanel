// Package meshtun 三层隧道的数据面：把组网虚拟 IP 变成真正可 ping 的地址。
//
// 拓扑：
//
//	主机A TUN ──WSS(出站)──> 面板路由 <──WSS(出站)── 主机B TUN
//
// 与 relay 包的关键区别：relay 是「一条 WS = 一条 TCP/UDP 流」的字节管道，
// 这里每条连接承载的是**该主机的全部 IP 包**。之所以不需要流多路复用，
// 是因为 IP 包头本身带源/目的地址，天然就是多路复用的。
//
// 面板侧只做一件事：读 IPv4 头拿目的地址 → 查 mesh_ip 找到目标主机 →
// 写到目标主机的隧道。它不解析传输层，也不缓存、不重排。
package meshtun

import (
	"encoding/binary"
	"fmt"
	"net/netip"
)

// ipv4HeaderLen IPv4 固定头长度。带 options 的包会更长，但目的地址位置不变。
const ipv4HeaderLen = 20

// MaxPacketSize 单包上限。取 65535（IP 包理论最大）+ 余量，
// 缓冲区按此分配，避免大包被截断。
const MaxPacketSize = 65535

// IPv4Dst 从 IP 包中取出目的地址。
//
// 只支持 IPv4：组网网段 10.10.0.0/24 是 IPv4，首版不做 IPv6。
// 非 IPv4 或长度不足的包返回错误，由调用方丢弃并计数。
func IPv4Dst(pkt []byte) (netip.Addr, error) {
	if len(pkt) < ipv4HeaderLen {
		return netip.Addr{}, fmt.Errorf("包长不足 IPv4 头: %d", len(pkt))
	}
	// 首字节高 4 位是版本号。
	if pkt[0]>>4 != 4 {
		return netip.Addr{}, fmt.Errorf("不是 IPv4 包（版本 %d）", pkt[0]>>4)
	}
	// IHL（低 4 位）是头长度，单位 4 字节。options 让头变长，但目的地址固定在 16..20。
	ihl := int(pkt[0]&0x0f) * 4
	if ihl < ipv4HeaderLen || len(pkt) < ihl {
		return netip.Addr{}, fmt.Errorf("IPv4 头长度非法: %d", ihl)
	}
	var a [4]byte
	copy(a[:], pkt[16:20])
	return netip.AddrFrom4(a), nil
}

// IPv4Src 从 IP 包中取出源地址（用于日志与统计）。
func IPv4Src(pkt []byte) (netip.Addr, error) {
	if len(pkt) < ipv4HeaderLen {
		return netip.Addr{}, fmt.Errorf("包长不足 IPv4 头: %d", len(pkt))
	}
	if pkt[0]>>4 != 4 {
		return netip.Addr{}, fmt.Errorf("不是 IPv4 包")
	}
	var a [4]byte
	copy(a[:], pkt[12:16])
	return netip.AddrFrom4(a), nil
}

// IPv4Checksum 计算 IPv4 头校验和（网段内主机地址固定，构建回包时需要）。
func IPv4Checksum(hdr []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(hdr); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(hdr[i:]))
	}
	if len(hdr)%2 == 1 {
		sum += uint32(hdr[len(hdr)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}
