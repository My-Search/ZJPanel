package edgewaf

import (
	"sync"
	"time"
)

// 超限验证状态按站点、策略、来源 IP 和 UA 绑定；验证通过或过期前，同一客户端持续收到验证页。
const (
	verificationTTL = 5 * time.Minute
	verificationCap = 65536
)

type verificationStore struct {
	mu      sync.Mutex
	entries map[string]verificationEntry
	sweep   time.Time
}

type verificationEntry struct {
	action  string
	expires time.Time
}

func (s *verificationStore) action(key string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.entries[key]
	if !ok {
		return ""
	}
	if !v.expires.After(now) {
		delete(s.entries, key)
		return ""
	}
	return v.action
}

func (s *verificationStore) set(key, action string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]verificationEntry{}
	}
	if !now.Before(s.sweep) {
		for k, v := range s.entries {
			if !v.expires.After(now) {
				delete(s.entries, k)
			}
		}
		s.sweep = now.Add(time.Minute)
	}
	if _, ok := s.entries[key]; !ok && len(s.entries) >= verificationCap {
		return
	}
	s.entries[key] = verificationEntry{action: action, expires: now.Add(verificationTTL)}
}

func (s *verificationStore) clear(key string) {
	s.mu.Lock()
	delete(s.entries, key)
	s.mu.Unlock()
}

func (e *Engine) verificationKey(q Request, profile string) string {
	return e.opaque("verification", q.Site+"\x00"+profile+"\x00"+q.IP+"\x00"+q.Headers.Get("User-Agent"))
}

func (e *Engine) clearVerification(q Request) {
	name, _ := e.config.resolve(q.Site, q.Path, q.Method)
	e.verifications.clear(e.verificationKey(q, name))
}
