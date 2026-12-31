package agent

import "testing"

func TestSupportsCaps(t *testing.T) {
	linuxNew := []string{"metrics", "processes", "transfer", "browse", "upgrade", "defense", "audit", "firewall", "portfwd", "shell"}
	if !supportsCaps("linux", linuxNew, "transfer") || !supportsCaps("linux", linuxNew, "firewall") || !supportsCaps("linux", linuxNew, "processes") {
		t.Fatal("新版 Linux Agent 应支持全部能力")
	}
	winNew := []string{"metrics", "transfer", "browse", "upgrade", "portfwd", "shell"}
	if !supportsCaps("windows", winNew, "transfer") || !supportsCaps("windows", winNew, "portfwd") || !supportsCaps("windows", winNew, "shell") || !supportsCaps("windows", winNew, "browse") {
		t.Fatal("Windows Agent 应支持文件传输、目录浏览、端口转发与终端")
	}
	if !supportsCaps("windows", append(winNew, "fsresolve"), "fsresolve") {
		t.Fatal("新版 Agent 应支持跨平台路径解析 fsresolve")
	}
	if supportsCaps("windows", winNew, "defense") || supportsCaps("darwin", winNew, "firewall") {
		t.Fatal("Windows/macOS 不应具备 Linux 特权能力")
	}
	// 旧版 Agent 无 caps：Linux 保留 legacy 能力，但不支持 transfer/shell。
	if !supportsCaps("linux", nil, "defense") || supportsCaps("linux", nil, "transfer") || supportsCaps("linux", nil, "shell") || supportsCaps("linux", nil, "fsresolve") || supportsCaps("linux", nil, "processes") {
		t.Fatal("旧版 Linux Agent 的 legacy 能力判断错误")
	}
	// exec 是新协议（旧 Agent 会静默忽略 exec_start，命令永远等不到结果），
	// 旧版/未上报 caps 必须判为不支持，让面板提示升级而不是挂死。
	if supportsCaps("linux", nil, "exec") || supportsCaps("", nil, "exec") {
		t.Fatal("旧版 Agent 不应被当成支持 exec")
	}
	if !supportsCaps("windows", append(winNew, "exec"), "exec") || !supportsCaps("linux", append(linuxNew, "exec"), "exec") {
		t.Fatal("上报 exec 的新版 Agent 应被判定为支持")
	}
	if supportsCaps("linux", nil, "firewall_v2") || supportsCaps("linux", linuxNew, "firewall_v2") || !supportsCaps("linux", append(linuxNew, "firewall_v2"), "firewall_v2") {
		t.Fatal("按协议匹配必须由 Agent 明确声明，不能沿用旧版能力")
	}
	if supportsCaps("linux", nil, "firewall_v3") || supportsCaps("linux", linuxNew, "firewall_v3") || !supportsCaps("linux", append(linuxNew, "firewall_v3"), "firewall_v3") {
		t.Fatal("管理来源策略必须显式支持")
	}
	if supportsCaps("windows", nil, "defense") {
		t.Fatal("旧版 Windows Agent 不应被当成 Linux")
	}
}
