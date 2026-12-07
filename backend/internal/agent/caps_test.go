package agent

import "testing"

func TestSupportsCaps(t *testing.T) {
	linuxNew := []string{"metrics", "transfer", "upgrade", "defense", "audit", "firewall", "portfwd"}
	if !supportsCaps("linux", linuxNew, "transfer") || !supportsCaps("linux", linuxNew, "firewall") {
		t.Fatal("新版 Linux Agent 应支持全部能力")
	}
	winNew := []string{"metrics", "transfer", "upgrade"}
	if !supportsCaps("windows", winNew, "transfer") {
		t.Fatal("Windows Agent 应支持文件传输")
	}
	if supportsCaps("windows", winNew, "defense") || supportsCaps("darwin", winNew, "firewall") {
		t.Fatal("Windows/macOS 不应具备 Linux 特权能力")
	}
	// 旧版 Agent 无 caps：Linux 保留 legacy 能力，但不支持 transfer。
	if !supportsCaps("linux", nil, "defense") || supportsCaps("linux", nil, "transfer") {
		t.Fatal("旧版 Linux Agent 的 legacy 能力判断错误")
	}
	if supportsCaps("windows", nil, "defense") {
		t.Fatal("旧版 Windows Agent 不应被当成 Linux")
	}
}
