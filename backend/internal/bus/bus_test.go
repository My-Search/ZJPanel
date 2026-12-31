package bus

import "testing"

func TestUnsubscribeDuringPublish(t *testing.T) {
	b := New()
	var off func()
	b.Subscribe("event", func(map[string]any) { off(); off() })
	off = b.Subscribe("event", func(map[string]any) { t.Error("仍调用已退订的回调") })
	count := 0
	b.Subscribe("event", func(map[string]any) { count++ })
	b.Publish("event", nil)
	b.Publish("event", nil)
	if count != 2 {
		t.Fatal("误退订了其他回调")
	}
}
