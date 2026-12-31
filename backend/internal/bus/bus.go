package bus

import (
	"slices"
	"sync"
	"sync/atomic"
)

// Bus 按订阅顺序同步分发。回调在锁外执行，可以在回调中订阅或退订。
type Handler func(payload map[string]any)

type subscription struct {
	fn     Handler
	closed atomic.Bool
}

type Bus struct {
	mu       sync.RWMutex
	handlers map[string][]*subscription
}

func New() *Bus { return &Bus{handlers: map[string][]*subscription{}} }

// Subscribe 返回幂等退订函数。已取过快照但尚未调用的订阅也会跳过。
func (b *Bus) Subscribe(topic string, h Handler) func() {
	s := &subscription{fn: h}
	b.mu.Lock()
	b.handlers[topic] = append(b.handlers[topic], s)
	b.mu.Unlock()
	return func() {
		if s.closed.Swap(true) {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		hs := slices.DeleteFunc(b.handlers[topic], func(other *subscription) bool { return other == s })
		if len(hs) == 0 {
			delete(b.handlers, topic)
		} else {
			b.handlers[topic] = hs
		}
	}
}

func (b *Bus) Publish(topic string, payload map[string]any) {
	b.mu.RLock()
	hs := slices.Clone(b.handlers[topic])
	b.mu.RUnlock()
	if payload == nil {
		payload = map[string]any{}
	}
	for _, s := range hs {
		if s.closed.Load() {
			continue
		}
		func() {
			defer func() { _ = recover() }()
			s.fn(payload)
		}()
	}
}
