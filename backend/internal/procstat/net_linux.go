//go:build linux

package procstat

import (
	"encoding/binary"
	"errors"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Linux 按进程网络字节：
//   - 内核 inet_diag（NETLINK_SOCK_DIAG）批量 dump 所有 TCP 套接字，tcp_info 里
//     tcpi_bytes_acked / tcpi_bytes_received 是连接级累计字节；
//   - /proc/<pid>/fd 里的 "socket:[inode]" 反查套接字归属进程；
//   - 每次采样把「连接累计字节」的增量累加到 PID 上，连接消失后不再贡献（短连接会
//     少算最后一段，与 nethogs 之外的多数实现一致）。
//
// 只覆盖 TCP：UDP 没有内核字节计数器。容器/非 root 下 dump 或 /proc/<pid>/fd 可能
// 不可读，此时返回 supported=false，前端不展示网速列。

const (
	netlinkSockDiag  = 4  // NETLINK_SOCK_DIAG
	sockDiagByFamily = 20 // SOCK_DIAG_BY_FAMILY
	nlmsgDone        = 3
	nlmsgError       = 2

	inetDiagInfo = 2      // INET_DIAG_INFO 属性类型
	idiagExtInfo = 1 << 2 // idiag_ext 位掩码：带上 INFO 属性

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

type linuxNetSampler struct {
	mu   sync.Mutex
	prev map[uint32]netCounter // inode → 上次观测的累计字节
	acc  map[int32]netCounter  // pid  → 本次会话累计字节
}

func newNetSampler() netSampler {
	return &linuxNetSampler{prev: map[uint32]netCounter{}, acc: map[int32]netCounter{}}
}

func (s *linuxNetSampler) Close() {}

func (s *linuxNetSampler) Sample(pids []int32) (map[int32]netCounter, bool) {
	// 非 root 读不到别人进程的 fd（/proc/1/fd 必为 root 所有）：此时归因不了套接字，
	// 直接报「不支持」，避免给所有进程显示假的 0 B/s。
	if _, err := os.ReadDir("/proc/1/fd"); err != nil {
		return nil, false
	}
	socks, err := dumpTcpSockets()
	if err != nil {
		return nil, false
	}
	owners := socketOwners(pids)

	s.mu.Lock()
	defer s.mu.Unlock()

	nextPrev := make(map[uint32]netCounter, len(socks))
	keep := make(map[int32]netCounter, len(pids))
	for _, pid := range pids {
		keep[pid] = s.acc[pid] // 没有套接字的进程也建基线，便于下轮差分
	}
	for _, sk := range socks {
		pid, ok := owners[sk.inode]
		if !ok {
			continue // 不属于本轮可见进程（其它用户 / 其它 netns / 正在关闭）
		}
		nextPrev[sk.inode] = netCounter{in: sk.recv, out: sk.sent}
		cur := keep[pid]
		if old, ok := s.prev[sk.inode]; ok && sk.recv >= old.in && sk.sent >= old.out {
			cur.in += sk.recv - old.in
			cur.out += sk.sent - old.out
		}
		keep[pid] = cur
	}
	s.prev = nextPrev
	s.acc = keep
	return keep, true
}

// socketOwners 扫描 /proc/<pid>/fd 建立 socket inode → PID 的映射。
func socketOwners(pids []int32) map[uint32]int32 {
	owners := make(map[uint32]int32, len(pids))
	for _, pid := range pids {
		dir := "/proc/" + strconv.Itoa(int(pid)) + "/fd"
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			link, err := os.Readlink(dir + "/" + e.Name())
			if err != nil {
				continue
			}
			if inode, ok := parseSocketLink(link); ok {
				owners[inode] = pid
			}
		}
	}
	return owners
}

// parseSocketLink 解析 "socket:[12345]" 形式的 /proc fd 链接。
func parseSocketLink(link string) (uint32, bool) {
	if len(link) < 10 || link[0] != 's' {
		return 0, false
	}
	if link[:8] != "socket:[" || link[len(link)-1] != ']' {
		return 0, false
	}
	n, err := strconv.ParseUint(link[8:len(link)-1], 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(n), true
}

// dumpTcpSockets 一次 dump IPv4 + IPv6 的全部 TCP 套接字。
func dumpTcpSockets() ([]tcpSocket, error) {
	out := make([]tcpSocket, 0, 128)
	var lastErr error
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		socks, err := dumpDiagFamily(family)
		if err != nil {
			lastErr = err
			continue
		}
		out = append(out, socks...)
	}
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func dumpDiagFamily(family uint8) ([]tcpSocket, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, netlinkSockDiag)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, err
	}
	tv := unix.NsecToTimeval(int64(2 * time.Second))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return nil, err
	}

	// struct inet_diag_req_v2：family/protocol/ext/states + 全零 sockid（dump 全部）。
	req := make([]byte, 16+56)
	binary.LittleEndian.PutUint32(req[0:], uint32(len(req)))
	binary.LittleEndian.PutUint16(req[4:], sockDiagByFamily)
	binary.LittleEndian.PutUint16(req[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	binary.LittleEndian.PutUint32(req[8:], 1) // seq
	req[16] = family
	req[17] = unix.IPPROTO_TCP
	req[18] = idiagExtInfo
	binary.LittleEndian.PutUint32(req[20:], 0xFFFFFFFF) // idiag_states：全部状态

	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, err
	}

	socks := make([]tcpSocket, 0, 64)
	buf := make([]byte, 64*1024)
	for {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				return socks, nil // 超时：拿到多少算多少
			}
			return socks, err
		}
		done, err := parseDiagDump(buf[:n], &socks)
		if err != nil {
			return socks, err
		}
		if done {
			return socks, nil
		}
	}
}

// parseDiagDump 解析一帧 netlink 数据，追加套接字；done 表示收到 NLMSG_DONE。
func parseDiagDump(buf []byte, out *[]tcpSocket) (done bool, err error) {
	for len(buf) >= 16 {
		msgLen := int(binary.LittleEndian.Uint16(buf[0:]))
		msgType := binary.LittleEndian.Uint16(buf[2:])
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
