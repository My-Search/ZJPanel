//go:build darwin

package tun

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// utunControlName macOS 系统自带的 utun 内核控制器。
// 注意：这不是 /dev/tun 设备节点，而是 AF_SYSTEM 控制 socket。
const utunControlName = "com.apple.net.utun_control"

// Darwin 上 x/sys/unix 没有导出这两个常量（它们属于 <sys/sys_domain.h> 与
// <net/if_utun.h>），这里按系统头文件的值本地定义。
const (
	// sysprotoControl = SYSPROTO_CONTROL，AF_SYSTEM 的协议号。
	sysprotoControl = 2
	// utunOptIfname = UTUN_OPT_IFNAME，getsockopt 取网卡名的选项号。
	utunOptIfname = 2
)

// darwinDevice macOS utun。
//
// 与 Linux 最大的差异：读写都带 4 字节地址族头（网络字节序的 AF_INET/AF_INET6）。
// Read 时要剥掉，Write 时要补上，否则内核会拒收或解析错乱。
type darwinDevice struct {
	f    *os.File // 仅用于关闭
	fd   int
	name string
	// rbuf 读缓冲：比最大包长多 4 字节留给地址族头，避免高频读时反复分配。
	rbuf []byte
	// wbuf 写缓冲：避免每次发包都分配。容量 = 4 字节头 + 最大包长。
	wbuf []byte
}

// Open 打开一张 utun 网卡。
//
// 需要 root（LaunchDaemon 默认就是 root）。
// name 必须是 utunN 形式；留空让内核分配，实际名字用 Device.Name() 取。
func Open(cfg Config) (Device, error) {
	unit := uint32(0) // 0 = 内核自动分配下一个空闲 utunN
	if cfg.Name != "" {
		var n int
		if _, err := fmt.Sscanf(cfg.Name, "utun%d", &n); err != nil || n < 0 {
			return nil, fmt.Errorf("macOS 的 TUN 网卡名必须是 utunN 形式: %q", cfg.Name)
		}
		// 内核的 unit 从 1 开始：unit=1 → utun0。
		unit = uint32(n + 1)
	}

	fd, err := unix.Socket(unix.AF_SYSTEM, unix.SOCK_DGRAM, sysprotoControl)
	if err != nil {
		return nil, fmt.Errorf("创建 utun 控制 socket 失败: %w", err)
	}
	// 任一步失败都要关闭 fd，否则会泄漏并留下孤儿 utunN 设备。
	closeOnErr := func(err error) (Device, error) {
		_ = unix.Close(fd)
		return nil, err
	}

	ctl := &unix.CtlInfo{}
	copy(ctl.Name[:], utunControlName)
	if err := unix.IoctlCtlInfo(fd, ctl); err != nil {
		return closeOnErr(fmt.Errorf("查询 utun 控制器失败: %w", err))
	}
	if err := unix.Connect(fd, &unix.SockaddrCtl{ID: ctl.Id, Unit: unit}); err != nil {
		return closeOnErr(fmt.Errorf("连接 utun 控制器失败（需要 root）: %w", err))
	}
	// 回读内核分配的实际网卡名。刚 attach 时偶发失败，重试几次。
	var name string
	var gerr error
	for i := 0; i < 5; i++ {
		name, gerr = unix.GetsockoptString(fd, unix.AF_SYS_CONTROL, utunOptIfname)
		if gerr == nil && name != "" {
			break
		}
	}
	if gerr != nil || name == "" {
		if gerr == nil {
			gerr = fmt.Errorf("网卡名为空")
		}
		return closeOnErr(fmt.Errorf("读取 utun 网卡名失败: %w", gerr))
	}

	// 与 Linux 同理：utun 是字符设备，Go netpoller 不支持，必须非阻塞 +
	// unix.Read/unix.Write 轮询。这里从 os.NewFile 手里 dup 一份 fd 专用于读写。
	if err := unix.SetNonblock(fd, true); err != nil {
		return closeOnErr(fmt.Errorf("设置 utun 非阻塞失败: %w", err))
	}
	dupFD, err := unix.Dup(fd)
	if err != nil {
		return closeOnErr(fmt.Errorf("复制 utun fd 失败: %w", err))
	}
	_ = unix.SetNonblock(dupFD, true)

	return &darwinDevice{
		f:    os.NewFile(uintptr(fd), name), // 仅用于关闭
		fd:   dupFD,
		name: name,
		rbuf: make([]byte, 4+65535),
		wbuf: make([]byte, 4+65535),
	}, nil
}

func (d *darwinDevice) Name() string { return d.name }

// ReadPacket 读一个包并剥掉 4 字节地址族头。非阻塞 + poll 等就绪，
// 数据到达立即返回，不再固定睡 20ms；poll 超时只用于响应 ctx 取消。
func (d *darwinDevice) ReadPacket(ctx context.Context, buf []byte) (int, error) {
	pfd := []unix.PollFd{{Fd: int32(d.fd), Events: unix.POLLIN}}
	for {
		n, err := unix.Read(d.fd, d.rbuf)
		if err == nil {
			if n <= 4 {
				return 0, nil // 空包/异常短包
			}
			return copy(buf, d.rbuf[4:n]), nil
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

// WritePacket 补 4 字节地址族头后写入。
func (d *darwinDevice) WritePacket(pkt []byte) error {
	if len(pkt) == 0 {
		return nil
	}
	fam := uint32(unix.AF_INET)
	// 首字节高 4 位是 IP 版本号：6 → IPv6。
	if pkt[0]>>4 == 6 {
		fam = unix.AF_INET6
	}
	if len(pkt)+4 > len(d.wbuf) {
		d.wbuf = make([]byte, 4+len(pkt))
	}
	binary.BigEndian.PutUint32(d.wbuf[:4], fam)
	copy(d.wbuf[4:], pkt)
	out := d.wbuf[:4+len(pkt)]
	for {
		_, err := unix.Write(d.fd, out)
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

func (d *darwinDevice) Close() error {
	if d.fd > 0 {
		_ = unix.Close(d.fd)
		d.fd = -1
	}
	// 关闭原始 fd 即销毁 utunN 设备。
	return d.f.Close()
}

// Configure 用 ifconfig / route 配置地址与路由。
func Configure(name string, prefix netip.Prefix, mtu int) error {
	if !hasCommand("ifconfig") || !hasCommand("route") {
		return missingCmdErr("ifconfig/route", "macOS 自带，若缺失请检查系统完整性")
	}
	// utun 是点对点链路，ifconfig 需要「本端地址 对端地址」。
	// 对端用网段内前一个地址（10.10.0.2 → 10.10.0.1，即面板占位地址）。
	peer := prefix.Addr().Prev()
	if err := run("ifconfig", name, "inet", prefix.Addr().String(), peer.String(), "up"); err != nil {
		return err
	}
	if err := run("ifconfig", name, "mtu", fmt.Sprint(normalizeMTU(mtu))); err != nil {
		return err
	}
	// 组网网段整段指向该网卡。
	return run("route", "-n", "add", "-net", "10.10.0.0/24", "-interface", name)
}

// Cleanup 删掉路由。macOS 关闭 fd 后网卡消失，路由需显式清理。
func Cleanup(name string) {
	_ = run("route", "-n", "delete", "-net", "10.10.0.0/24", "-interface", name)
}
