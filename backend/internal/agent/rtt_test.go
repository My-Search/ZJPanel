package agent

import (
	"strconv"
	"testing"
	"time"
)

// 控制面 RTT 用 tick 的 seq 反算：只接受本次连接上的有效 pong，
// 且超过 45s 没有新测量必须归零，不能让半开连接永远显示旧延迟。
func TestRTTMeasurementAndExpiry(t *testing.T) {
	c := &conn{}
	s := &Service{conns: map[uint]*conn{1: c}}

	if got := s.RTT(1); got != 0 {
		t.Fatalf("尚未收到 pong 时应视为未测量，实际 %d", got)
	}
	if got := s.RTT(99); got != 0 {
		t.Fatalf("没有连接的主机应返回 0，实际 %d", got)
	}

	// 模拟 30ms 前发出 tick，pong 原样带回 seq。
	seq := strconv.FormatInt(time.Now().Add(-30*time.Millisecond).UnixNano(), 10)
	s.onPong(c, map[string]any{"seq": seq})
	if got := s.RTT(1); got <= 0 || got > int64(time.Second) {
		t.Fatalf("应测出合理的正 RTT，实际 %dµs", got)
	}

	// 超过 45s 无新 pong：旧值不得继续冒充实时延迟。
	c.rttAt.Store(time.Now().Add(-46 * time.Second).UnixNano())
	if got := s.RTT(1); got != 0 {
		t.Fatalf("过期测量应返回 0，实际 %d", got)
	}

	// 非法 seq 不得覆盖已有有效值。
	c.rttUs.Store(1234)
	c.rttAt.Store(time.Now().UnixNano())
	s.onPong(c, map[string]any{"seq": "not-a-number"})
	if got := s.RTT(1); got != 1234 {
		t.Fatalf("非法 pong 不应覆盖测量值，实际 %d", got)
	}
}
