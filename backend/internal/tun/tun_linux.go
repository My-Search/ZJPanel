//go:build linux

package tun

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TUN 设备名长度上限（IFNAMSIZ），含结尾 NUL。
const ifNameSize = unix.IFNAMSIZ

// linuxDevice Linux TUN：/dev/net/tun + TUNSETIFF。
//
// 关键点：内核在写方向接受裸 IP 包，读方向也返回裸 IP 包，没有 macOS 那种
// 4 字节地址族头，所以这里读写都不需要额外处理。
//
// 读写必须用 unix.Read/unix.Write 而不是 os.File.Read：TUN 是字符设备，
// Go 的 netpoller 不支持它（会报 "not pollable"）。因此 fd 以非阻塞模式持有，
// 遇到 EAGAIN 时短暂轮询（100ms），由外层 ctx 取消退出。
type linuxDevice struct {
	f    *os.File // 仅用于关闭（dup 出来的 fd 需单独关）
	fd   int
	name string
}

// Open 打开（必要时创建）一张 TUN 网卡。
//
// 需要 CAP_NET_ADMIN：Agent 以 root 运行（systemd 无 User=），满足前提。
// 若 /dev/net/tun 不存在，说明宿主机内核没加载 tun 模块，会返回可读的错误。
func Open(cfg Config) (Device, error) {
	raw, err := os.OpenFile("/dev/net/tun", os.O_RDWR, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("宿主机没有 /dev/net/tun：请先加载 tun 模块（modprobe tun）")
		}
		return nil, fmt.Errorf("打开 /dev/net/tun 失败: %w", err)
	}

	name := cfg.Name
	if name == "" {
		name = "zj0"
	}
	if len(name) >= ifNameSize {
		_ = raw.Close()
		return nil, fmt.Errorf("网卡名过长（最多 %d 字节）: %s", ifNameSize-1, name)
	}

	// ifreq 布局：char name[16]; short flags; ...
	var ifr [unix.IFNAMSIZ + 64]byte
	copy(ifr[:], name)
	// IFF_TUN = 三层设备（不是 TAP 二层），IFF_NO_PI = 不附带 4 字节包信息头。
	// 少了 IFF_NO_PI，每次 read 都会多出 4 字节（flags+proto），必须自己剥掉。
	*(*uint16)(unsafe.Pointer(&ifr[unix.IFNAMSIZ])) = unix.IFF_TUN | unix.IFF_NO_PI

	fd := raw.Fd()
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, uintptr(unix.TUNSETIFF), uintptr(unsafe.Pointer(&ifr[0]))); errno != 0 {
		_ = raw.Close()
		if errno == unix.EPERM {
			return nil, fmt.Errorf("创建 TUN 需要 CAP_NET_ADMIN（Agent 需以 root 运行）")
		}
		return nil, fmt.Errorf("TUNSETIFF 失败: %w", errno)
	}
	// 内核可能改写了名字（同名已存在时复用），以 ioctl 回填的为准。
	actual := string(ifr[:clen(ifr[:])])

	// 【关键】os.OpenFile 打开的 fd 会被 Go 放进 runtime poller，而 TUN 是字符设备，
	// epoll 不支持它，Read 会直接报 "not pollable"。所以：
	//   1. 先设非阻塞（避免 Read 卡死 goroutine）；
	//   2. 用 os.NewFile 包装时不要让 netpoller 接管 —— 直接持有 fd 用 unix.Read 读。
	// 这里保留 *os.File 只用于关闭，读写走 unix.Read/unix.Write。
	if err := unix.SetNonblock(int(fd), true); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("设置 TUN 非阻塞失败: %w", err)
	}
	// 从 os.File 手里把 fd 摘出来（dup 一份，原 File 只负责关闭）。
	dupFD, err := unix.Dup(int(fd))
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("复制 TUN fd 失败: %w", err)
	}
	_ = unix.SetNonblock(dupFD, true)

	return &linuxDevice{f: raw, fd: dupFD, name: actual}, nil
}

// clen 返回 NUL 结尾字符串的有效长度。
func clen(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return len(b)
}

func (d *linuxDevice) Name() string { return d.name }

// ReadPacket 读一个包。非阻塞 fd + poll 等就绪，而不是固定睡眠。
//
// 为什么不用 Go netpoller：TUN 是字符设备，netpoller 只接管 socket/pipe，
// 直接 Read 会报 not pollable。但内核本身支持对 TUN fd 做 poll/epoll：
// 数据到达立即返回，不再有固定 20ms 的唤醒延迟（那会给每跳凭空加 20ms）。
// poll 的超时只用于给 ctx 取消一个响应点。
func (d *linuxDevice) ReadPacket(ctx context.Context, buf []byte) (int, error) {
	pfd := []unix.PollFd{{Fd: int32(d.fd), Events: unix.POLLIN}}
	for {
		n, err := unix.Read(d.fd, buf)
		if err == nil {
			return n, nil
		}
		if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
			for {
				pfd[0].Revents = 0
				nready, perr := unix.Poll(pfd, 100)
				if perr == unix.EINTR {
					continue
				}
				if perr != nil {
					return 0, perr
				}
				if nready > 0 {
					break
				}
				if ctx.Err() != nil {
					return 0, ctx.Err()
				}
			}
			continue
		}
		return 0, err
	}
}

func (d *linuxDevice) WritePacket(pkt []byte) error {
	for {
		_, err := unix.Write(d.fd, pkt)
		if err == nil {
			return nil
		}
		if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		return err
	}
}

func (d *linuxDevice) Close() error {
	if d.fd > 0 {
		_ = unix.Close(d.fd)
		d.fd = -1
	}
	// 关闭原始 File 会释放 TUN 设备引用（引用计数归零时内核删除网卡）。
	return d.f.Close()
}

// Configure 用 iproute2 配置地址与路由。
//
// 之所以走命令行而不是 netlink：项目其它地方（nft / netsh / ss）也都是命令行范式，
// 行为与运维手工排查一致，出错时 stderr 可直接回显给用户。
func Configure(name string, prefix netip.Prefix, mtu int) error {
	if !hasCommand("ip") {
		return missingCmdErr("ip", "请安装 iproute2（Alpine: apk add iproute2；Debian: apt install iproute2）")
	}
	if err := run("ip", "addr", "replace", prefix.String(), "dev", name); err != nil {
		return err
	}
	if err := run("ip", "link", "set", "dev", name, "mtu", fmt.Sprint(normalizeMTU(mtu))); err != nil {
		return err
	}
	// 组网只跑 IPv4：在建卡阶段就关掉该网卡的 IPv6，否则内核会在网卡 up 时
	// 自动发 IPv6 路由通告/邻居请求，这些帧经隧道到达面板只会被判为非法包丢弃，
	// 在 UI 上表现为「有丢包但 ping 正常」，误导排查。
	// 全局禁用 IPv6 的内核没有这个 sysctl，写失败忽略即可。
	_ = os.WriteFile("/proc/sys/net/ipv6/conf/"+name+"/disable_ipv6", []byte("1"), 0o644)
	if err := run("ip", "link", "set", "dev", name, "up"); err != nil {
		return err
	}
	// 注入组网网段路由：让发往 10.10.0.0/24 的包进 TUN。
	// replace 保证重复执行幂等（Agent 重连/重启会重跑）。
	if err := run("ip", "route", "replace", "10.10.0.0/24", "dev", name); err != nil {
		return err
	}
	return nil
}

// Cleanup 关闭后清理路由。网卡随 fd 关闭消失，路由也要显式删掉，
// 否则内核会留一条指向不存在设备的黑洞路由。
func Cleanup(name string) {
	_ = run("ip", "route", "del", "10.10.0.0/24", "dev", name)
}
