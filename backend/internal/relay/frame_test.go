package relay

import "testing"

func TestHelloValidate(t *testing.T) {
	cases := []struct {
		name string
		h    hello
		ok   bool
	}{
		{"entry 正常", hello{Role: "entry", HostID: 1, SpecID: 2, DstHost: 3, DstAddr: "127.0.0.1", DstPort: 80, Proto: "tcp"}, true},
		{"entry 缺 spec", hello{Role: "entry", HostID: 1, DstHost: 3, DstAddr: "127.0.0.1", DstPort: 80, Proto: "tcp"}, false},
		{"entry 缺目标主机", hello{Role: "entry", HostID: 1, SpecID: 2, DstAddr: "127.0.0.1", DstPort: 80, Proto: "tcp"}, false},
		{"entry 端口越界", hello{Role: "entry", HostID: 1, SpecID: 2, DstHost: 3, DstAddr: "127.0.0.1", DstPort: 70000, Proto: "tcp"}, false},
		{"entry 协议非法", hello{Role: "entry", HostID: 1, SpecID: 2, DstHost: 3, DstAddr: "127.0.0.1", DstPort: 80, Proto: "sctp"}, false},
		{"target 正常", hello{Role: "target", Ticket: "abc", StreamID: "rs-1"}, true},
		{"target 缺 ticket", hello{Role: "target", StreamID: "rs-1"}, false},
		{"target 缺 streamId", hello{Role: "target", Ticket: "abc"}, false},
		{"未知角色", hello{Role: "relay"}, false},
	}
	for _, c := range cases {
		err := c.h.validate()
		if c.ok && err != nil {
			t.Errorf("%s: 期望通过，实际报错 %v", c.name, err)
		}
		if !c.ok && err == nil {
			t.Errorf("%s: 期望拒绝，实际通过", c.name)
		}
	}
}
