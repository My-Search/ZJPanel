//go:build windows

package tun

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"syscall"
	"unsafe"
)

// Wintun 是 Windows 上唯一可用的开源三层 TUN 驱动（WireGuard 官方维护，
// 预编译 DLL 带微软签名，许可允许随软件分发，需附许可文本）。
//
// 这里不引入 wireguard-go：它的 tun 包要求 wintun.dll 落在 exe 同目录，
// 而我们把 DLL 嵌进 Agent 二进制并在启动时释放到安装目录（单文件分发）。
// Wintun 的 C API 面很小，直接绑比引一整个依赖更可控。
var (
	wintunDLL = syscall.NewLazyDLL("wintun.dll")

	procCreateAdapter  = wintunDLL.NewProc("WintunCreateAdapter")
	procOpenAdapter    = wintunDLL.NewProc("WintunOpenAdapter")
	procCloseAdapter   = wintunDLL.NewProc("WintunCloseAdapter")
	procStartSession   = wintunDLL.NewProc("WintunStartSession")
	procEndSession     = wintunDLL.NewProc("WintunEndSession")
	procReadWaitEvent  = wintunDLL.NewProc("WintunGetReadWaitEvent")
	procReceivePacket  = wintunDLL.NewProc("WintunReceivePacket")
	procReleaseRecv    = wintunDLL.NewProc("WintunReleaseReceivePacket")
	procAllocSend      = wintunDLL.NewProc("WintunAllocateSendPacket")
	procSendPacket     = wintunDLL.NewProc("WintunSendPacket")
	procGetAdapterLUID = wintunDLL.NewProc("WintunGetAdapterLUID")
)

const (
	// 会话环形缓冲容量 4 MiB，与 WireGuard 官方示例一致。
	wintunRingCapacity = 0x400000
	// 无包可读时 WintunReceivePacket 返回该错误码（ERROR_NO_MORE_ITEMS）。
	errorNoMoreItems = syscall.Errno(259)
)

// adapterLUID Windows 网卡唯一标识（保留给需要按 LUID 配置的场景）。
type adapterLUID struct {
	LowPart  uint32
	HighPart int32
}

// windowsDevice Wintun 适配器 + 会话。
//
// 与 Linux/macOS 的 fd 式读写不同，Wintun 是共享内存环形缓冲：
//   - 收：WintunReceivePacket 取包，用完必须 Release
//   - 发：WintunAllocateSendPacket 申请空间，填好 SendPacket 提交
//
// 没有阻塞读，需配合会话的读等待事件（WintunGetReadWaitEvent）。
type windowsDevice struct {
	adapter uintptr
	session uintptr
	name    string
	event   syscall.Handle

	sendMu sync.Mutex // AllocSend 的缓冲是会话级互斥资源，发送必须串行
}

// Open 创建/复用 Wintun 适配器并开会话。需要管理员权限（LocalSystem 满足）。
// 首次创建会触发驱动安装，可能耗时数秒。
func Open(cfg Config) (Device, error) {
	if err := wintunDLL.Load(); err != nil {
		return nil, fmt.Errorf("加载 wintun.dll 失败（Agent 安装不完整？）: %w", err)
	}

	name := cfg.Name
	if name == "" {
		name = "ZJPanel"
	}
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, fmt.Errorf("适配器名非法: %w", err)
	}
	tunnelType, _ := syscall.UTF16PtrFromString("ZJPanel")

	// 先尝试复用同名适配器：Agent 重启后不必每次新建虚拟网卡。
	adapter, _, _ := procOpenAdapter.Call(uintptr(unsafe.Pointer(namePtr)))
	if adapter == 0 {
		// GUID 传 0 让 Wintun 自行生成并持久化，重启后仍是同一张网卡。
		a, _, callErr := procCreateAdapter.Call(
			uintptr(unsafe.Pointer(namePtr)),
			uintptr(unsafe.Pointer(tunnelType)),
			0,
		)
		if a == 0 {
			return nil, fmt.Errorf("创建 Wintun 适配器失败: %v（企业环境若启用驱动白名单，需放行 wintun 驱动）", callErr)
		}
		adapter = a
	}

	session, _, callErr := procStartSession.Call(adapter, wintunRingCapacity)
	if session == 0 {
		procCloseAdapter.Call(adapter)
		return nil, fmt.Errorf("启动 Wintun 会话失败: %v", callErr)
	}

	// 读等待事件：无包时等它而不是忙轮询（忙轮询会把一个核打满）。
	ev, _, evErr := procReadWaitEvent.Call(session)
	if ev == 0 {
		procEndSession.Call(session)
		procCloseAdapter.Call(adapter)
		return nil, fmt.Errorf("获取 Wintun 读等待事件失败: %v", evErr)
	}

	return &windowsDevice{
		adapter: adapter,
		session: session,
		name:    name,
		event:   syscall.Handle(ev),
	}, nil
}

func (d *windowsDevice) Name() string { return d.name }

// ReadPacket 读一个包：先取包，取不到就等事件。
//
// WintunReceivePacket 返回的内存由 Wintun 持有，必须在下次调用前 Release，
// 所以先拷到调用方的 buf 再 Release。
func (d *windowsDevice) ReadPacket(ctx context.Context, buf []byte) (int, error) {
	for {
		var size uint32
		pkt, _, callErr := procReceivePacket.Call(d.session, uintptr(unsafe.Pointer(&size)))
		if pkt != 0 {
			n := int(size)
			if n > len(buf) {
				n = len(buf) // 超长包截断（MTU 已配置，正常不会发生）
			}
			copy(buf[:n], unsafe.Slice((*byte)(unsafe.Pointer(pkt)), n))
			procReleaseRecv.Call(d.session, pkt)
			return n, nil
		}
		if !errors.Is(callErr, errorNoMoreItems) {
			return 0, fmt.Errorf("Wintun 收包失败: %v", callErr)
		}
		// 无包：等会话事件。1s 超时是防御性的，正常有包会立即唤醒。
		// WaitForSingleObject 返回 (result, err)：超时时 err 为 nil 且 result 为
		// WAIT_TIMEOUT(258)；此时不当作错误，只借机检查 ctx 是否已取消，
		// 保证关隧道时读 goroutine 能退出。
		if res, err := syscall.WaitForSingleObject(d.event, 1000); err != nil {
			return 0, err
		} else if res != 0 { // 非 WAIT_OBJECT_0（超时/放弃）
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			default:
			}
		}
	}
}

// WritePacket 申请发送缓冲 → 拷贝 → 提交。
func (d *windowsDevice) WritePacket(pkt []byte) error {
	if len(pkt) == 0 {
		return nil
	}
	d.sendMu.Lock()
	defer d.sendMu.Unlock()

	ptr, _, callErr := procAllocSend.Call(d.session, uintptr(len(pkt)))
	if ptr == 0 {
		return fmt.Errorf("Wintun 申请发送缓冲失败: %v", callErr)
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(pkt)), pkt)
	procSendPacket.Call(d.session, ptr)
	return nil
}

func (d *windowsDevice) Close() error {
	if d.session != 0 {
		procEndSession.Call(d.session)
		d.session = 0
	}
	// 适配器故意保留：下次 Open 复用，避免反复创建/删除虚拟网卡。
	// 真正删除由卸载流程（Cleanup）负责。
	d.adapter = 0
	return nil
}

// Configure 用 netsh 配置地址与路由（Agent 以 LocalSystem 运行，无需额外提权）。
func Configure(name string, prefix netip.Prefix, mtu int) error {
	if !hasCommand("netsh") {
		return missingCmdErr("netsh", "Windows 自带，若缺失说明系统组件损坏")
	}
	mask := prefixMask(prefix.Bits())
	if err := run("netsh", "interface", "ipv4", "set", "address",
		"name="+name, "static", prefix.Addr().String(), mask); err != nil {
		return err
	}
	// MTU 失败不致命（默认 1500 也能跑），忽略即可，不让它阻断隧道建立。
	_ = run("netsh", "interface", "ipv4", "set", "subinterface",
		name, "mtu="+fmt.Sprint(normalizeMTU(mtu)), "store=persistent")
	// 组网只跑 IPv4：关闭该适配器的 IPv6 绑定，避免内核自动发路由器通告/邻居请求
	// （这些帧经隧道到达面板会被判非法包，UI 上显示成「有丢包」但 ping 正常）。
	_ = run("netsh", "interface", "ipv6", "set", "interface",
		"name="+name, "admin=disable")
	// 组网网段整段指向该接口。
	return run("netsh", "interface", "ipv4", "add", "route",
		"prefix=10.10.0.0/24", "interface="+name, "store=active")
}

// Cleanup 删掉路由（适配器保留以便下次复用）。
func Cleanup(name string) {
	_ = run("netsh", "interface", "ipv4", "delete", "route",
		"prefix=10.10.0.0/24", "interface="+name)
}

// prefixMask 把前缀长度转成点分十进制掩码（/24 → 255.255.255.0）。
func prefixMask(bits int) string {
	var m [4]byte
	for i := 0; i < 4; i++ {
		if bits >= 8*(i+1) {
			m[i] = 0xff
		} else if rem := bits - 8*i; rem > 0 {
			m[i] = byte(0xff << (8 - rem))
		}
	}
	return fmt.Sprintf("%d.%d.%d.%d", m[0], m[1], m[2], m[3])
}
