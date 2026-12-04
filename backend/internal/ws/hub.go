package ws

import (
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Hub 中心 WebSocket 广播器：按主题（sitecheck/metrics/logmap/cert-run 等）管理订阅。
// 终端与 docker exec 用独立专用 WS 端点（有输入/回放协议），不走 Hub。
//
// 每个连接有独立发送队列与写协程：Broadcast 只做非阻塞入队，
// 死连接/慢客户端不会阻塞事件发布方或智能体 runner；队列满直接断开，由前端重连并回补。

type client struct {
	hub   *Hub
	topic string
	conn  *websocket.Conn
	ch    chan []byte
	done  chan struct{}
	once  sync.Once
}

func (c *client) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close(websocket.StatusGoingAway, "slow consumer")
	})
}

func (c *client) enqueue(data []byte) {
	select {
	case c.ch <- data:
	case <-c.done:
	default:
		c.close()
	}
}

func (c *client) writeLoop() {
	ticker := time.NewTicker(keepAlive)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case data := <-c.ch:
			ctx, cancel := writeCtx()
			err := c.conn.Write(ctx, websocket.MessageText, data)
			cancel()
			if err != nil {
				c.close()
				return
			}
		case <-ticker.C:
			ctx, cancel := writeCtx()
			err := c.conn.Ping(ctx)
			cancel()
			if err != nil {
				c.close()
				return
			}
		}
	}
}

type Hub struct {
	mu     sync.RWMutex
	topics map[string]map[*client]struct{}
}

func NewHub() *Hub {
	return &Hub{topics: map[string]map[*client]struct{}{}}
}

func (h *Hub) Register(topic string, conn *websocket.Conn) func() {
	c := &client{
		hub: h, topic: topic, conn: conn,
		ch: make(chan []byte, 256), done: make(chan struct{}),
	}
	h.mu.Lock()
	if h.topics[topic] == nil {
		h.topics[topic] = map[*client]struct{}{}
	}
	h.topics[topic][c] = struct{}{}
	h.mu.Unlock()
	go c.writeLoop()
	return func() {
		c.close()
		h.unregister(topic, c)
	}
}

// unregister 由读循环结束或慢客户端触发（close 本身幂等）。
func (h *Hub) unregister(topic string, c *client) {
	h.mu.Lock()
	delete(h.topics[topic], c)
	h.mu.Unlock()
}

func (h *Hub) Broadcast(topic string, data []byte) {
	h.mu.RLock()
	cs := make([]*client, 0, len(h.topics[topic]))
	for c := range h.topics[topic] {
		cs = append(cs, c)
	}
	h.mu.RUnlock()
	for _, c := range cs {
		c.enqueue(data)
	}
	if len(cs) == 0 && data != nil {
		slog.Debug("ws 广播无订阅者", "topic", topic)
	}
}

func (h *Hub) Count(topic string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.topics[topic])
}
