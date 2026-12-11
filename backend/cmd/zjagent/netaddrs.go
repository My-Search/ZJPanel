package main

import (
	"net"
	"sort"
)

// localNetAddrs 返回本机所有单播地址（去重排序），随 hello 上报给面板。
//
// 面板据此判断「这台 Agent 是否就是跑面板的那台机器」：host 网络模式下两者的
// 接口地址完全一致，交集非空即命中，从而允许 AI 直接用内置浏览器打开
// 127.0.0.1:端口，而不是绕到 host_exec 里 curl。
//
// 只跳过组播/链路本地/未指定地址：回环也保留，因为面板与宿主机共享 netns 时
// 两边都能看到 127.0.0.1，命中即说明是同一台机器。
func localNetAddrs() []string {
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
