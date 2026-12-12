package procstat

import (
	"encoding/binary"
	"errors"
	"strconv"
)

// netlink inet_diag 报文解析：与操作系统无关，Linux 采样器与单测共用。
//
// 关键布局（内核 struct nlmsghdr）：
//
//	__u32 nlmsg_len     // 偏移 0
//	__u16 nlmsg_type    // 偏移 4
//	__u16 nlmsg_flags   // 偏移 6
//	__u32 nlmsg_seq     // 偏移 8
//	__u32 nlmsg_pid     // 偏移 12
//
// 长度是 32 位、类型在偏移 4 之后，不能按 16 位长度读（会把长度高半字当成 type）。

const (
	netlinkSockDiag  = 4  // NETLINK_SOCK_DIAG
	sockDiagByFamily = 20 // SOCK_DIAG_BY_FAMILY
	nlmsgDone        = 3
	nlmsgError       = 2

	inetDiagInfo = 2 // INET_DIAG_INFO 属性类型
	// idiagExtInfo 是请求里 idiag_ext 的位掩码：内核按 1 << (INET_DIAG_INFO - 1) 判断
	// 是否需要下发 INET_DIAG_INFO 属性（即 1<<1 = 2）。写成 1<<2 会变成 VEGASINFO，
	// 结果拿不到 tcp_info，所有套接字的累计字节都是 0。
	idiagExtInfo = 1 << (inetDiagInfo - 1)

	diagMsgLen = 72 // struct inet_diag_msg

	// struct tcp_info 里累计字节字段的偏移（内核 4.2+ 稳定）：前 8 字节基础字段，
	// 24 个 u32 之后是 pacing_rate/max_pacing_rate，再接 bytes_acked/bytes_received。
	tcpInfoAckedOff = 120
	tcpInfoRecvOff  = 128
	tcpInfoMinLen   = 136
)

type tcpSocket struct {
	inode      uint32
	sent, recv uint64
}

// netlink 请求标志（与 unix.NLM_F_REQUEST / unix.NLM_F_DUMP 同值，避免在无平台
// 依赖的解析文件里引入 unix 包）。
const (
	nlFlagRequest = 0x1
	nlFlagDump    = 0x300
)

// buildDiagRequest 构造一次 SOCK_DIAG_BY_FAMILY 全量 dump 请求：
// nlmsghdr(16) + struct inet_diag_req_v2(56)，sockid 全零表示不限五元组，
// idiag_ext 带上 INET_DIAG_INFO 以拿到 tcp_info 累计字节。
func buildDiagRequest(family, protocol uint8) []byte {
	req := make([]byte, 16+56)
	binary.LittleEndian.PutUint32(req[0:], uint32(len(req))) // nlmsg_len（u32）
	binary.LittleEndian.PutUint16(req[4:], sockDiagByFamily) // nlmsg_type（u16）
	binary.LittleEndian.PutUint16(req[6:], nlFlagRequest|nlFlagDump)
	binary.LittleEndian.PutUint32(req[8:], 1) // nlmsg_seq
	req[16] = family
	req[17] = protocol
	req[18] = idiagExtInfo
	binary.LittleEndian.PutUint32(req[20:], 0xFFFFFFFF) // idiag_states：全部状态
	return req
}

// parseDiagDump 解析一帧 netlink 数据，追加套接字；done 表示收到 NLMSG_DONE。
func parseDiagDump(buf []byte, out *[]tcpSocket) (done bool, err error) {
	for len(buf) >= 16 {
		msgLen := int(binary.LittleEndian.Uint32(buf[0:]))
		msgType := binary.LittleEndian.Uint16(buf[4:])
		if msgLen < 16 || msgLen > len(buf) {
			return true, nil // 长度异常：结束本轮
		}
		payload := buf[16:msgLen]
		switch msgType {
		case nlmsgDone:
			return true, nil
		case nlmsgError:
			return true, errors.New("inet_diag: netlink error")
		case sockDiagByFamily:
			if sk, ok := parseDiagMsg(payload); ok {
				*out = append(*out, sk)
			}
		}
		next := (msgLen + 3) &^ 3 // 4 字节对齐
		if next > len(buf) {
			break
		}
		buf = buf[next:]
	}
	return false, nil
}

func parseDiagMsg(payload []byte) (tcpSocket, bool) {
	if len(payload) < diagMsgLen {
		return tcpSocket{}, false
	}
	inode := binary.LittleEndian.Uint32(payload[68:])
	if inode == 0 {
		return tcpSocket{}, false
	}
	attrs := payload[diagMsgLen:]
	for len(attrs) >= 4 {
		alen := int(binary.LittleEndian.Uint16(attrs[0:]))
		atype := binary.LittleEndian.Uint16(attrs[2:])
		if alen < 4 || alen > len(attrs) {
			break
		}
		if atype == inetDiagInfo && alen-4 >= tcpInfoMinLen {
			info := attrs[4:alen]
			sent := binary.LittleEndian.Uint64(info[tcpInfoAckedOff:])
			recv := binary.LittleEndian.Uint64(info[tcpInfoRecvOff:])
			return tcpSocket{inode: inode, sent: sent, recv: recv}, true
		}
		next := (alen + 3) &^ 3
		if next > len(attrs) {
			break
		}
		attrs = attrs[next:]
	}
	return tcpSocket{}, false
}

// parseSocketLink 解析 "socket:[12345]" 形式的 /proc fd 链接。
func parseSocketLink(link string) (uint32, bool) {
	if len(link) < 10 || link[:8] != "socket:[" || link[len(link)-1] != ']' {
		return 0, false
	}
	n, err := strconv.ParseUint(link[8:len(link)-1], 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(n), true
}
