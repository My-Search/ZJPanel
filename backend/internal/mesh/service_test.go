package mesh

import "testing"

func TestNextFreeIP(t *testing.T) {
	// 空池从 .2 开始（.1 保留给面板）。
	ip, ok := nextFreeIP(nil)
	if !ok || ip != "10.10.0.2" {
		t.Fatalf("空池应分配 10.10.0.2，实际 %q ok=%v", ip, ok)
	}

	// 跳过已占用地址。
	ip, ok = nextFreeIP([]string{"10.10.0.2", "10.10.0.3"})
	if !ok || ip != "10.10.0.4" {
		t.Fatalf("应跳过已占用分配 10.10.0.4，实际 %q", ip)
	}

	// 中间空洞优先复用。
	ip, ok = nextFreeIP([]string{"10.10.0.2", "10.10.0.4"})
	if !ok || ip != "10.10.0.3" {
		t.Fatalf("应复用空洞 10.10.0.3，实际 %q", ip)
	}

	// 池满（.2~.254 全部占用）。
	used := make([]string, 0, 253)
	for i := 2; i <= 254; i++ {
		used = append(used, "10.10.0."+itoa(i))
	}
	if _, ok := nextFreeIP(used); ok {
		t.Fatal("地址池应已耗尽")
	}
}

func TestValidateMeshCIDR(t *testing.T) {
	ok := []string{"10.10.0.2", "10.10.0.254", "10.10.0.1"}
	for _, ip := range ok {
		if !ValidateMeshCIDR(ip) {
			t.Errorf("%s 应在组网网段内", ip)
		}
	}
	bad := []string{"10.10.1.1", "192.168.1.1", "", "abc"}
	for _, ip := range bad {
		if ValidateMeshCIDR(ip) {
			t.Errorf("%s 不应在组网网段内", ip)
		}
	}
}

func TestHasCap(t *testing.T) {
	caps := "metrics,transfer,relay,shell"
	if !hasCap(caps, "relay") {
		t.Fatal("应识别 relay 能力")
	}
	if hasCap(caps, "firewall") {
		t.Fatal("不应识别不存在的 firewall 能力")
	}
	if hasCap("", "relay") {
		t.Fatal("空 caps 不应识别任何能力")
	}
}

// itoa 避免为测试引入 strconv（保持与生产代码一致的零依赖风格）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
