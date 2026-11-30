// 路由感知的公网网卡探测：用于决定是否启用「防私网源 IP 欺骗」。
//
// 判定规则（对应设计文档 4.1）：
//   - 找到 /proc/net/route 中 Destination=0 且 RTF_UP 的默认路由网卡（多条取 Metric 最小）；
//   - 若该网卡同时承载与 RFC1918/CGNAT 有交集的 VPC 私网路由（阿里云/腾讯云/AWS 常见），
//     跳过全局私网欺骗拦截，保证同 VPC 的云数据库与内网节点天然互通；
//   - 典型海外 VPS（主网卡仅公网 IP + 公网网关）则启用过滤。
package firewall

import (
	"bufio"
	"encoding/binary"
	"net"
	"os"
	"strconv"
	"strings"
)

// RouteProbe 路由探测结果。
type RouteProbe struct {
	Interface string `json:"interface,omitempty"`
	VPC       bool   `json:"vpc"`    // 默认路由网卡同时承载私网路由
	Filter    bool   `json:"filter"` // 是否启用防欺骗
}

// DetectRoute 探测默认公网网卡与 VPC 共存情况。
func DetectRoute() RouteProbe {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return RouteProbe{}
	}
	defer file.Close()

	type row struct {
		iface  string
		dest   uint32
		mask   uint32
		metric int
		up     bool
	}
	var rows []row
	sc := bufio.NewScanner(file)
	first := true
	for sc.Scan() {
		if first { // 表头
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 8 {
			continue
		}
		dest, err1 := parseHexUint32(fields[1])
		mask, err2 := parseHexUint32(fields[7])
		flags, err3 := strconv.ParseUint(fields[3], 16, 32)
		metric, err4 := strconv.Atoi(fields[6])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			continue
		}
		rows = append(rows, row{
			iface: fields[0], dest: dest, mask: mask, metric: metric, up: flags&0x1 != 0,
		})
	}

	// 选 Metric 最小的默认路由
	wan := ""
	bestMetric := int(^uint(0) >> 1)
	for _, r := range rows {
		if r.dest == 0 && r.up && r.metric < bestMetric {
			wan, bestMetric = r.iface, r.metric
		}
	}
	if wan == "" {
		return RouteProbe{}
	}

	privateNets := privateNets()
	for _, r := range rows {
		if r.iface != wan || r.mask == 0 {
			continue
		}
		routeNet := &net.IPNet{IP: uint32ToIP(r.dest), Mask: net.IPMask(uint32ToIP(r.mask))}
		for _, pn := range privateNets {
			if cidrOverlap(routeNet, pn) {
				return RouteProbe{Interface: wan, VPC: true, Filter: false}
			}
		}
	}
	return RouteProbe{Interface: wan, Filter: true}
}

func parseHexUint32(s string) (uint32, error) {
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, err
	}
	// /proc/net/route 是主机字节序的小端表示：把 32 位按字节反转成网络序。
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(v))
	return binary.BigEndian.Uint32(b), nil
}

func uint32ToIP(v uint32) net.IP {
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func privateNets() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range PrivateCIDRsV4 {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func cidrOverlap(a, b *net.IPNet) bool {
	return a.Contains(b.IP) || b.Contains(a.IP)
}
