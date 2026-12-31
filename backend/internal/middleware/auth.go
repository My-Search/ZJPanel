package middleware

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/pkg"
)

// Auth 基于 HttpOnly Cookie 的内存会话（单管理员面板足够）。
// 终端/WS 端点同样走 Cookie 鉴权；MCP 走独立 API Key，不经过这里。
//
// 每个会话签发时记录当时用户的密码哈希指纹，并在每次请求时回查数据库
// 校验指纹：密码被修改（无论经面板 API 还是带外改库）后，旧会话立即失效，
// 防止"短暂 DB 写窗口换取 24h 持久会话"的驻留攻击。

type session struct {
	UserID   uint
	Username string
	PwFP     string // 签发时用户密码哈希的指纹
	Expires  time.Time
	lifetime context.Context
	cancel   context.CancelFunc
}

type Auth struct {
	mu       sync.Mutex
	sessions map[string]*session
	// pwFP 由 boot 注入：按用户 ID 返回当前密码哈希指纹（false=用户不存在）。
	pwFP func(uid uint) (string, bool)
}

const (
	CookieName  = "zjp_session"
	maxSessions = 1024
)

// NewAuth pwFP 为密码指纹回查函数（绑定当前凭据）。
func NewAuth(pwFP func(uid uint) (string, bool)) *Auth {
	return &Auth{sessions: map[string]*session{}, pwFP: pwFP}
}

func isHTTPS(c *gin.Context) bool {
	return c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
}

func (a *Auth) revokeLocked(token string) {
	if s := a.sessions[token]; s != nil {
		delete(a.sessions, token)
		s.cancel()
	}
}

// Login 轮换当前浏览器的会话。服务端与 Cookie 使用相同的绝对有效期。
func (a *Auth) Login(c *gin.Context, uid uint, username, pwHash string) {
	const ttl = 24 * time.Hour
	token := pkg.RandomHex(32)
	expires := time.Now().Add(ttl)
	lifetime, cancel := context.WithDeadline(context.Background(), expires)
	a.mu.Lock()
	if ck, err := c.Request.Cookie(CookieName); err == nil {
		a.revokeLocked(ck.Value)
	}
	if len(a.sessions) >= maxSessions {
		var oldestKey string
		var oldestExp time.Time
		for k, s := range a.sessions {
			if s.lifetime.Err() != nil {
				a.revokeLocked(k)
				continue
			}
			if oldestKey == "" || s.Expires.Before(oldestExp) {
				oldestKey, oldestExp = k, s.Expires
			}
		}
		if len(a.sessions) >= maxSessions {
			a.revokeLocked(oldestKey)
		}
	}
	a.sessions[token] = &session{UserID: uid, Username: username, PwFP: pkg.PwFingerprint(pwHash),
		Expires: expires, lifetime: lifetime, cancel: cancel}
	a.mu.Unlock()
	http.SetCookie(c.Writer, &http.Cookie{
		Name: CookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: isHTTPS(c), SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds()),
	})
}

func (a *Auth) Logout(c *gin.Context) {
	if ck, err := c.Request.Cookie(CookieName); err == nil {
		a.mu.Lock()
		a.revokeLocked(ck.Value)
		a.mu.Unlock()
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: CookieName, Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isHTTPS(c), SameSite: http.SameSiteLaxMode})
}

func (a *Auth) Current(c *gin.Context) *session {
	ck, err := c.Request.Cookie(CookieName)
	if err != nil {
		return nil
	}
	a.mu.Lock()
	s := a.sessions[ck.Value]
	if s == nil || s.lifetime.Err() != nil {
		a.revokeLocked(ck.Value)
		a.mu.Unlock()
		return nil
	}
	uid, fp := s.UserID, s.PwFP
	a.mu.Unlock()

	// 数据库查询不持锁；期间可能发生注销、改密或会话淘汰。
	cur, ok := a.pwFP(uid)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions[ck.Value] != s {
		return nil
	}
	if !ok || cur != fp || !time.Now().Before(s.Expires) {
		a.revokeLocked(ck.Value)
		return nil
	}
	snapshot := *s
	return &snapshot
}

// SessionLifetime 仅供 Require 保护下的长连接使用，注销、改密、到期均取消。
func SessionLifetime(c *gin.Context) context.Context {
	return c.MustGet("session").(*session).lifetime
}

func (a *Auth) UpdateUsername(uid uint, username string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.sessions {
		if s.UserID == uid {
			s.Username = username
		}
	}
}

// RevokeAllForUser 吊销指定用户的全部会话（改密码后调用）。
func (a *Auth) RevokeAllForUser(uid uint) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for t, s := range a.sessions {
		if s.UserID == uid {
			a.revokeLocked(t)
		}
	}
}

// Require 登录中间件；命中后注入 session 供 handler 使用。
func (a *Auth) Require() gin.HandlerFunc {
	return func(c *gin.Context) {
		s := a.Current(c)
		if s == nil {
			loc := i18n.Negotiate(c.GetHeader("X-ZJPanel-Locale"), c.GetHeader("Accept-Language"))
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": i18n.T(loc, "auth.not_logged_in", nil),
				"code":  "auth.not_logged_in",
			})
			return
		}
		c.Set("session", s)
		c.Next()
	}
}
