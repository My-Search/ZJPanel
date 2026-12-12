//go:build linux

package procstat

import (
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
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
// 报文结构（nlmsghdr / inet_diag_msg / tcp_info）的解析在 diag_parse.go。

type linuxNetSampler struct {
	mu     sync.Mutex
	prev   map[uint32]netCounter // inode → 上次观测的累计字节
	acc    map[int32]netCounter  // pid  → 本次会话累计字节
	warned bool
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
	if len(socks) == 0 && tcpSocketsVisible() {
		s.mu.Lock()
		warn := !s.warned
		s.warned = true
		s.mu.Unlock()
		if warn {
			slog.Warn("进程网速不可用：内核有 TCP 连接，但 inet_diag 未解析出套接字",
				"hint", "已自动隐藏网速列，避免显示假的 0 B/s；请检查内核版本与容器权限")
		}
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

// tcpSocketsVisible 直接读 /proc/net/tcp{,6} 判断内核里到底有没有 TCP 套接字。
// 用作 inet_diag 解析的自检：内核明明有连接、dump 却一条都没解析出来时，说明
// 报文解析与内核不匹配，此时返回「不支持」让 UI 隐藏网速列，而不是给所有进程
// 显示假 0 B/s（v1.18.3 之前就是这种静默失败）。
func tcpSocketsVisible() bool {
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s := string(b)
		i := strings.IndexByte(s, '\n') // 跳过表头
		if i >= 0 && strings.TrimSpace(s[i+1:]) != "" {
			return true
		}
	}
	return false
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

	// nlmsghdr(16) + struct inet_diag_req_v2(56)：family/protocol/ext/states + 全零 sockid。
	// 长度 u32@0、类型 u16@4、flags u16@6、seq u32@8，与内核 nlmsghdr 一致。
	req := buildDiagRequest(family, unix.IPPROTO_TCP)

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
