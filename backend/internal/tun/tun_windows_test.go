// Windows 侧纯逻辑：前缀长度 → 点分十进制掩码。
//
// 为什么值得测：netsh 的 set address 只接受点分掩码，而调用方传的是前缀长度。
// 换算错一位（如 /24 变成 255.255.255.128）会让网卡落在错误的子网里，
// 表现为「隧道已建立但 ping 不通邻居」，且 netsh 不会报错。
package tun

import "testing"

func TestPrefixMask(t *testing.T) {
	cases := []struct {
		bits int
		want string
	}{
		{0, "0.0.0.0"},
		{1, "128.0.0.0"},
		{8, "255.0.0.0"},
		{9, "255.128.0.0"},
		{16, "255.255.0.0"},
		{24, "255.255.255.0"},
		{25, "255.255.255.128"},
		{30, "255.255.255.252"},
		{32, "255.255.255.255"},
	}
	for _, c := range cases {
		if got := prefixMask(c.bits); got != c.want {
			t.Errorf("prefixMask(%d) = %s, want %s", c.bits, got, c.want)
		}
	}
}

// /24 是组网网段 10.10.0.0/24 的实际用法，单独钉死防止回归。
func TestPrefixMaskMeshSubnet(t *testing.T) {
	if got := prefixMask(24); got != "255.255.255.0" {
		t.Errorf("组网网段 /24 的掩码应为 255.255.255.0, 实际 %s", got)
	}
}