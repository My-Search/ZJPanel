package ws

import (
	"context"
	"time"
)

// 写超时只用于单个 WS 帧；广播已改为每客户端队列，慢连接会被快速切断而不是拖住生产者。
var writeTimeout = 10 * time.Second

// keepAlive 服务端主动 Ping 的间隔：穿透代理的空闲断连，也用于发现半开连接。
var keepAlive = 25 * time.Second

func writeCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), writeTimeout)
}
