package pkg

import "testing"

func TestIsCloudflareIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"104.16.1.1", true},    // 104.16.0.0/13
		{"172.64.0.1", true},    // 172.64.0.0/13
		{"162.158.10.10", true}, // 162.158.0.0/15
		{"2606:4700::1", true},  // IPv6
		{"8.8.8.8", false},
		{"203.0.113.9", false},
		{"104.16.1.1/32", false}, // 只接受裸 IP
		{"", false},
	}
	for _, c := range cases {
		if got := IsCloudflareIP(c.ip); got != c.want {
			t.Errorf("IsCloudflareIP(%q) = %v, want %v", c.ip, got, c.want)
		}
	}
}
