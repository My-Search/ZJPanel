// Package panelself 探测「面板自己」所处的网络边界。
//
// 为什么需要它：Agent 浏览器的 Chromium 是面板进程拉起的子进程，与面板共用同一个
// 网络命名空间，所以它看到的 127.0.0.1 就是面板所在命名空间的回环。官方部署走
// network_mode: host，此时那正是宿主机；换成 bridge/自定义网络后只是容器自己。
// 这个差异无法从配置推断（用户可能只改了 compose），只能由面板自检得出，供主机
// 标记、AI 提示词与前端徽标共用。
package panelself

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/pkg"
)

// envLoopbackScope 显式覆盖自检结果：host（回环即宿主机）| container（回环即容器）。
// 用于 Docker Desktop 等拿不到自身容器信息的特殊环境。
const envLoopbackScope = "ZJPANEL_LOOPBACK_SCOPE"

// inspectTimeout docker inspect 自身的超时（拿不到就退回 netns 比对）。
const inspectTimeout = 6 * time.Second

// Scope 面板自身的网络边界快照。
type Scope struct {
	// Containerized 面板进程是否跑在容器里。
	Containerized bool `json:"containerized"`
	// ContainerID 自身容器 ID（取不到为空，不影响判定）。
	ContainerID string `json:"containerId,omitempty"`
	// NetworkMode 容器网络模式（host/bridge/自定义网络名/container:xxx；非容器为 none）。
	NetworkMode string `json:"networkMode"`
	// LoopbackIsHost 面板的 127.0.0.1 是否就是宿主机回环。
	LoopbackIsHost bool `json:"loopbackIsHost"`
	// Detection 判定来源：env | binary | docker | netns | fallback。
	Detection string `json:"detection"`
	// Addrs 面板所处网络命名空间的单播地址（host 模式下即宿主机地址）。
	Addrs []string `json:"addrs"`
}

var (
	mu     sync.RWMutex
	cached *Scope
)

// Current 返回缓存的快照，尚未探测时立即探测一次。
func Current() *Scope {
	mu.RLock()
	s := cached
	mu.RUnlock()
	if s != nil {
		return s
	}
	return Detect()
}

// Detect 重新探测并写入缓存。启动时调一次即可，配置变更（换 compose 网络）需重启面板。
func Detect() *Scope {
	s := detect()
	mu.Lock()
	cached = s
	mu.Unlock()
	return s
}

// Set 注入快照（单测与需要固定结论的场景）。
func Set(s *Scope) {
	mu.Lock()
	cached = s
	mu.Unlock()
}

func detect() *Scope {
	s := &Scope{Addrs: netAddrs()}
	s.Containerized = runningInContainer()
	if s.Containerized {
		s.ContainerID = selfContainerID()
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(envLoopbackScope))); v == "host" || v == "container" {
		s.LoopbackIsHost = v == "host"
		s.NetworkMode = v
		s.Detection = "env"
		return s
	}
	if !s.Containerized {
		// 二进制/开发机直跑：回环就是本机。
		s.NetworkMode = "none"
		s.LoopbackIsHost = true
		s.Detection = "binary"
		return s
	}
	if mode, err := inspectNetworkMode(s.ContainerID); err == nil && mode != "" {
		s.NetworkMode = mode
		s.LoopbackIsHost = mode == "host"
		s.Detection = "docker"
		return s
	}
	// 没有 docker CLI/socket 时的兜底：pid: host 部署下 PID 1 是宿主 init，
	// 与它比对 netns 即可判断是否共享宿主网络栈（Linux 有效，其它平台直接不相等）。
	if sameNetNS() {
		s.NetworkMode = "host"
		s.LoopbackIsHost = true
		s.Detection = "netns"
		return s
	}
	s.NetworkMode = "unknown"
	s.Detection = "fallback"
	slog.Warn("无法确定面板网络模式，按「回环即容器」处理；如实际是 host 网络，可用环境变量 "+
		envLoopbackScope+"=host 覆盖", "containerId", s.ContainerID)
	return s
}

// inspectNetworkMode 用 docker inspect 读自身容器的 HostConfig.NetworkMode。
func inspectNetworkMode(containerID string) (string, error) {
	bin, err := exec.LookPath("docker")
	if err != nil {
		return "", err
	}
	candidates := make([]string, 0, 2)
	if containerID != "" {
		candidates = append(candidates, containerID)
	}
	// compose 的 container_name 也能被 inspect 接受，作为取不到 cgroup ID 时的补充。
	if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
		candidates = append(candidates, strings.TrimSpace(hn))
	}
	for _, ref := range candidates {
		ctx, cancel := context.WithTimeout(context.Background(), inspectTimeout)
		out, err := pkg.CommandContext(ctx, bin, "inspect", ref, "--format", "{{.HostConfig.NetworkMode}}").Output()
		cancel()
		if err != nil {
			continue
		}
		if mode := strings.TrimSpace(string(out)); mode != "" {
			return mode, nil
		}
	}
	return "", exec.ErrNotFound
}

// netAddrs 采集当前网络命名空间的单播地址（去重排序）。
func netAddrs() []string {
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{}, len(ifaces))
	out := make([]string, 0, len(ifaces))
	for _, a := range ifaces {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			continue
		}
		s := ip.String()
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// HasAddr 判断给定地址是否属于面板所在网络命名空间。只接受字面量 IP，
// 域名请先解析（见 Matches），避免在每次判定里阻塞 DNS。
func (s *Scope) HasAddr(addr string) bool {
	if s == nil {
		return false
	}
	ip := normalizeIP(addr)
	if ip == "" {
		return false
	}
	for _, a := range s.Addrs {
		if normalizeIP(a) == ip {
			return true
		}
	}
	return false
}

// Matches 判断主机地址（IP 或主机名）是否就是面板自己：IP 直接比，
// 域名解析后比（带超时，解析失败按不匹配处理）。
// 这里保留回环与容器网段：用户显式填 127.0.0.1 或 docker0 地址时，那一台就是面板自己。
func (s *Scope) Matches(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" || s == nil {
		return false
	}
	if normalizeIP(addr) != "" {
		return s.HasAddr(addr)
	}
	for _, ip := range resolveAddrs(addr, 1500*time.Millisecond) {
		if s.HasAddr(ip) {
			return true
		}
	}
	return false
}

// HasHostNetAddr 判断 Agent 上报的本机地址是否与面板重合，用于回答「这台 Agent
// 是否就是跑面板的机器」。与 HasAddr 的区别：排除那些每台机器都会有的地址——
// 回环（所有 Agent 都上报 127.0.0.1）、Docker 默认地址池 172.16/12（装了 Docker
// 的机器都有 172.17.0.1）、组网虚拟网段 10.10.0.0/24（面板自己分配的地址）。
// 不排除就会把任意 Docker 主机误判成「与面板同机」。
func (s *Scope) HasHostNetAddr(addr string) bool {
	if s == nil {
		return false
	}
	ipStr := normalizeIP(addr)
	if ipStr == "" {
		return false
	}
	ip := net.ParseIP(ipStr)
	if ip == nil || ip.IsLoopback() || hostIdentityExcluded(ip) {
		return false
	}
	for _, a := range s.Addrs {
		if normalizeIP(a) == ipStr {
			return true
		}
	}
	return false
}

// hostIdentityExcluded 见 HasHostNetAddr：这些网段不能用来认定「同一台机器」。
func hostIdentityExcluded(ip net.IP) bool {
	return dockerDefaultPool.Contains(ip) || meshCIDR.Contains(ip)
}

var (
	// dockerDefaultPool Docker 默认地址池，几乎每台装了 Docker 的机器都会有 172.17.0.1。
	dockerDefaultPool = mustCIDR("172.16.0.0/12")
	// meshCIDR 组网虚拟网段（mesh.CIDR），面板与 Agent 都可能持有同段地址。
	meshCIDR = mustCIDR("10.10.0.0/24")
)

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// normalizeIP 把地址归一为 IP 字符串；不是 IP 返回空串（含带端口的写法）。
func normalizeIP(addr string) string {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "[")
	addr = strings.TrimSuffix(addr, "]")
	if addr == "" {
		return ""
	}
	if ip := net.ParseIP(addr); ip != nil {
		return ip.String()
	}
	return ""
}

// resolveAddrs 解析域名（含超时）。解析失败返回 nil。
func resolveAddrs(host string, timeout time.Duration) []string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.IP.String())
	}
	return out
}

// runningInContainer 判断是否运行在容器内：/.dockerenv 或 cgroup 里能取到容器 ID。
func runningInContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return selfContainerID() != ""
}

// selfContainerID 从 cgroup/mountinfo 读取自身容器 ID（host 网络下 hostname 不可靠）。
func selfContainerID() string {
	for _, p := range []string{"/proc/self/cgroup", "/proc/1/cgroup", "/proc/self/mountinfo"} {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if id := parseContainerID(string(data)); id != "" {
			return id
		}
	}
	return ""
}

// parseContainerID 提取 64 位小写十六进制容器 ID，兼容 cgroup v1/v2 的各种写法
// （docker-<id>.scope、/docker/<id>、containerd/cri 等）。
func parseContainerID(text string) string {
	for _, field := range strings.FieldsFunc(text, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) {
		if len(field) == 64 {
			return field
		}
	}
	return ""
}

// sameNetNS 判断当前进程与 PID 1 是否共享网络命名空间（Linux；其它平台恒 false）。
func sameNetNS() bool {
	self, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		return false
	}
	init1, err := os.Stat("/proc/1/ns/net")
	if err != nil {
		return false
	}
	return os.SameFile(self, init1)
}

// ContainersShareHostNet 兼容旧调用：当前面板回环是否等于宿主机回环。
func ContainersShareHostNet() bool { return Current().LoopbackIsHost }
