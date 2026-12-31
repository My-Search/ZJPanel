package edgewaf

import (
	"math"
	"sync"
	"time"
)

type client struct {
	at, until time.Time
	tokens    float64
}
type baseline struct {
	second   int64
	requests int
	mean     float64
	windows  int
}
type limiter struct {
	mu      sync.Mutex
	clients map[string]*client
	traffic map[string]*baseline
	gc      time.Time
}

func (l *limiter) get(key string, now time.Time) *client {
	if l.clients == nil {
		l.clients = map[string]*client{}
		l.traffic = map[string]*baseline{}
	}
	if !now.Before(l.gc) {
		for k, v := range l.clients {
			if now.Sub(v.at) > 5*time.Minute && !now.Before(v.until) {
				delete(l.clients, k)
			}
		}
		l.gc = now.Add(time.Minute)
	}
	c := l.clients[key]
	if c == nil && len(l.clients) < 100000 {
		c = &client{}
		l.clients[key] = c
	}
	return c
}

// 临时限流和封禁只改进程内状态，不触发 Nginx 重载，不跨站点、策略版本继承。
func (l *limiter) ban(key string, seconds int, now time.Time) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.get(key, now)
	if c == nil {
		return time.Time{}
	}
	c.at = now
	c.until = now.Add(time.Duration(seconds) * time.Second)
	return c.until
}

func (l *limiter) check(scope, key string, p Profile, now time.Time) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if p.Rate == 0 && l.clients[key] == nil {
		return false, time.Time{}
	}
	c := l.get(key, now)
	if c == nil {
		return true, time.Time{}
	}
	if p.Rate == 0 || c.until.After(now) {
		return false, c.until
	}
	rate := float64(p.Rate)
	if p.Adaptive {
		b := l.traffic[scope]
		if b == nil {
			b = &baseline{second: now.Unix()}
			l.traffic[scope] = b
		}
		if now.Unix()-b.second > 30 {
			// 超过空闲窗口后从首个真实样本重新学习；不要把空窗计成 0 导致均值永远为 0。
			*b = baseline{second: now.Unix()}
		}
		if now.Unix() > b.second {
			if b.windows == 0 {
				b.mean = float64(b.requests)
			} else {
				b.mean = 0.95*b.mean + 0.05*min(float64(b.requests), 2*b.mean)
			}
			b.windows++
			b.requests = 0
			b.second = now.Unix()
		}
		b.requests++
		// 权重仅收紧单源上限，突发流量不会抬高管理员配置的最高速率。
		if b.windows >= 30 && float64(b.requests) > max(rate*2, b.mean*3) {
			rate = max(1, rate/2)
		}
	}
	capacity := float64(p.Burst + 1)
	if c.at.IsZero() {
		c.tokens = capacity
	} else {
		c.tokens = math.Min(capacity, c.tokens+max(0, now.Sub(c.at).Seconds())*rate)
	}
	// 并发请求获取锁的顺序可能不同于记录开始时间的顺序。
	if now.After(c.at) {
		c.at = now
	}
	if c.tokens < 1 {
		return true, time.Time{}
	}
	c.tokens--
	return false, time.Time{}
}
