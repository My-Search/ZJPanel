package procstat

import "encoding/binary"

// 本文件是平台无关的内核网络事件解析，Windows 采样器（net_windows.go）在 ETW 回调里
// 调用它。单独抽出来有两个原因：
//  1. 事件号语义容易记错，放在这里配一张完整的表，并有单测在任意平台守护；
//  2. 回调里只做「查表 + 取两个字段」这种确定性的小事，出错面收窄。

// netEventDirection 判定 Microsoft-Windows-Kernel-Network 的一条事件是不是
// 「带传输字节数的收发事件」，以及方向。
//
// 事件号来自该提供程序的 manifest（Windows 11 实测 wevtutil gp 输出）：
//
//	TCP IPv4  10 发送  11 接收
//	TCP IPv6  26 发送  27 接收
//	UDP IPv4  42 发送  43 接收
//	UDP IPv6  58 发送  59 接收
//
// 其余事件号（12~18 CONNECT/DISCONNECT/RETRANSMIT/ACCEPT/RECONNECT/FAIL/TCPCOPY、
// 28~34 对应的 IPv6 版本、49 UDP FAIL）的正文里没有可用字节数，**不能**按收发累计，
// 否则会把地址等字段当成传输量（v1.20.1 之前把 12/13/14/16 误当收发，就是这种错）。
func netEventDirection(id uint16) (out bool, ok bool) {
	switch id {
	case 10, 26, 42, 58:
		return true, true
	case 11, 27, 43, 59:
		return false, true
	}
	return false, false
}

// maxNetEventBytes 单条事件合理的传输字节上限。TCP 分段 / UDP 数据报都远小于它；
// 用它兜住「事件号映射错了、把地址当长度」这类解析事故，宁可少算也不显示天文数字。
const maxNetEventBytes = 256 << 20

// parseNetEventPayload 解析事件正文：前 4 字节 PID、其后 4 字节本次传输字节数。
// 正文之后还有地址/端口等字段，长度随 IPv4（36）/IPv6（60）与协议不同，所以只取
// 前 8 字节，多出来的字段不影响解析。
func parseNetEventPayload(ud []byte) (pid int32, size uint64, ok bool) {
	if len(ud) < 8 {
		return 0, 0, false
	}
	pid = int32(binary.LittleEndian.Uint32(ud[0:]))
	size = uint64(binary.LittleEndian.Uint32(ud[4:]))
	if pid <= 0 || size == 0 || size > maxNetEventBytes {
		return 0, 0, false
	}
	return pid, size, true
}
