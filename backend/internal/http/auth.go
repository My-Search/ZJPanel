package httpapi

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/backup"
	"zjpanel/backend/internal/cert"
	"zjpanel/backend/internal/compose"
	"zjpanel/backend/internal/docker"
	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/mesh"
	"zjpanel/backend/internal/meshtun"
	"zjpanel/backend/internal/metrics"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/opsagent"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
	"zjpanel/backend/internal/security"
	"zjpanel/backend/internal/sftp"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/sitecheck"
	"zjpanel/backend/internal/terminal"
	"zjpanel/backend/internal/update"
	"zjpanel/backend/internal/waf"
	"zjpanel/backend/internal/ws"
)

// Server 面板 HTTP 服务：路由装配与各服务实例在此聚合。
type Server struct {
	cfg    *pkg.Config
	db     *gorm.DB
	logins verificationLimiter
	auth   *middleware.Auth
	hub    *ws.Hub
	box    *pkg.SecretBox
	r      *gin.Engine

	// 服务实例由 boot 装配后注入（RegisterRoutes 前必须全部就绪）
	Nginx       *nginx.Service
	Sites       *site.Service
	Check       *sitecheck.Service
	Compose     *compose.Service
	Term        *terminal.Manager
	Sftp        *sftp.Manager
	Docker      *docker.Service
	Metrics     *metrics.Service
	Logmap      *logmap.Service
	Security    *security.Service
	WAF         *waf.Service
	EdgeWAF     *edgewaf.Manager
	Agent       *agent.Service
	PortForward *portforwardpanel.Service
	Mesh        *mesh.Service
	MeshTunnel  *meshtun.Service
	Cert        *cert.Service
	Updater     *update.Service
	Plugins     *plugin.Manager
	Notify      *notify.Service
	MCPReg      *mcp.Registry
	MCPSrv      *mcp.Server
	Backup      *backup.Service
	OpsAgent    *opsagent.Service
}

func NewServer(cfg *pkg.Config, db *gorm.DB, auth *middleware.Auth, hub *ws.Hub, box *pkg.SecretBox) *Server {
	gin.SetMode(gin.ReleaseMode)
	s := &Server{cfg: cfg, db: db, auth: auth, hub: hub, box: box, r: gin.New()}
	s.r.Use(gin.Logger(), gin.Recovery(), securityHeadersAndCSRF(), localeMiddleware())
	// 仅信任显式配置的反代 CIDR：直连客户端伪造 X-Forwarded-For 无法影响
	// ClientIP()（限速键位与审计日志 IP 均依赖它），防止限速绕过与日志造假。
	if err := s.r.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		slog.Warn("可信代理配置无效，回退为不信任任何代理", "err", err)
		_ = s.r.SetTrustedProxies(nil)
	}
	s.registerAuthRoutes()
	return s
}

// securityHeadersAndCSRF 注入基础安全响应头，并对携带 Origin 的状态变更请求执行同源校验
// （防御同 IP 不同端口或同父域兄弟子域利用 SameSite=Lax 发起的跨源表单/简单请求 CSRF）。
func securityHeadersAndCSRF() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "same-origin")

		m := c.Request.Method
		if m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions {
			p := c.Request.URL.Path
			// 外部 webhook 回调与 API Key 鉴权的 /mcp 不依赖浏览器 Cookie，豁免 Origin 校验
			if !strings.HasPrefix(p, "/api/pub/") && !strings.HasPrefix(p, "/mcp") {
				if !isSameOrigin(c.Request) {
					c.Abort()
					fail(c, http.StatusForbidden, "auth.origin_mismatch", nil)
					return
				}
			}
		}
		c.Next()
	}
}

// isSameOrigin 校验请求的 Origin 头（若存在）是否与当前 Host 同源；兼容本地 vite :5173 开发代理。
func isSameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if isLoopbackHost(u.Hostname()) && isLoopbackHost(hostOnly(r.Host)) && u.Port() == "5173" {
		return true
	}
	return false
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

func isLoopbackHost(h string) bool {
	return strings.EqualFold(h, "localhost") || h == "127.0.0.1" || h == "::1"
}

func (s *Server) Engine() *gin.Engine { return s.r }

// ---- 登录失败限速（每键每分钟 8 次，键位含真实 IP 与用户名两个维度）----

type failRecord struct {
	count   int
	pending int
	reset   time.Time
}

var failMu sync.Mutex
var failMap = map[string]*failRecord{}
var initMu sync.Mutex

const (
	loginFailWindow = time.Minute
	loginFailMax    = 8
	maxFailRecords  = 10000
)

// loginAllow 查询 key 是否仍在限速窗口内放行；不计入失败，不消耗尝试次数。
// 顺带清理过期记录，防止 failMap 无限增长。
func loginAllow(key string) bool {
	failMu.Lock()
	defer failMu.Unlock()
	now := time.Now()
	for k, fr := range failMap {
		if now.After(fr.reset) {
			delete(failMap, k)
		}
	}
	fr := failMap[key]
	if fr == nil {
		return true
	}
	return fr.count < loginFailMax
}

// loginRecordFail 记录一次登录失败；超出窗口即重建记录。
func loginRecordFail(key string) {
	failMu.Lock()
	defer failMu.Unlock()
	now := time.Now()
	fr := failMap[key]
	if fr == nil || now.After(fr.reset) {
		if len(failMap) >= maxFailRecords {
			for k, v := range failMap {
				if now.After(v.reset) {
					delete(failMap, k)
				}
			}
			if len(failMap) >= maxFailRecords {
				return
			}
		}
		failMap[key] = &failRecord{count: 1, reset: now.Add(loginFailWindow)}
		return
	}
	fr.count++
}

// 与 MCP 限速分开存储，登录窗口不保留输入的用户名。
type verificationLimiter struct {
	mu        sync.Mutex
	records   map[string]*failRecord
	nextSweep time.Time
}

type verificationResult uint8

const (
	verificationUnavailable verificationResult = iota // 仅释放名额，不增加或清零已有失败次数
	verificationFailed
	verificationPassed
)

// 验证前原子预留名额；返回 nil 表示已限速。finish 只在首次达到失败上限时返回 true。
func (l *verificationLimiter) reserve(keys ...string) (finish func(verificationResult) bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.records == nil {
		l.records = make(map[string]*failRecord)
	}
	if !now.Before(l.nextSweep) {
		for k, v := range l.records {
			if !now.Before(v.reset) {
				delete(l.records, k)
			}
		}
		l.nextSweep = now.Add(time.Second)
	}
	missing := 0
	for _, k := range keys {
		v := l.records[k]
		if v == nil {
			missing++
		} else if now.Before(v.reset) && v.count+v.pending >= loginFailMax {
			return nil
		}
	}
	if len(l.records)+missing > maxFailRecords {
		return nil
	}
	checks := make([]*failRecord, len(keys))
	for i, k := range keys {
		v := l.records[k]
		if v == nil || !now.Before(v.reset) {
			v = &failRecord{reset: now.Add(loginFailWindow)}
			l.records[k] = v
		}
		v.pending++
		checks[i] = v
	}
	return func(result verificationResult) bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		reached := false
		for i, v := range checks {
			v.pending--
			switch result {
			case verificationPassed:
				v.count = 0
			case verificationFailed:
				v.count++
				reached = reached || v.count == loginFailMax
			}
			if v.count == 0 && v.pending == 0 && l.records[keys[i]] == v {
				delete(l.records, keys[i])
			}
		}
		return reached
	}
}

// bcrypt 的长度上限按字节计，哈希失败时决不能写入空值。
func hashNewPassword(c *gin.Context, password string) (string, bool) {
	if len(password) > 72 {
		fail(c, http.StatusBadRequest, "auth.password_too_long", nil)
		return "", false
	}
	hash, err := pkg.BcryptHash(password)
	if err != nil {
		fail(c, http.StatusInternalServerError, "auth.unavailable", nil)
		return "", false
	}
	return hash, true
}

func (s *Server) verifyAccountChange(c *gin.Context, password, failureCode, action string) (*model.User, bool) {
	sess := s.auth.Current(c)
	if sess == nil {
		fail(c, http.StatusUnauthorized, "auth.not_logged_in", nil)
		return nil, false
	}
	finish := s.logins.reserve("account:" + c.ClientIP())
	if finish == nil {
		fail(c, http.StatusTooManyRequests, "auth.too_many_attempts", nil)
		return nil, false
	}
	var u model.User
	if err := s.db.First(&u, sess.UserID).Error; err != nil {
		finish(verificationUnavailable)
		fail(c, http.StatusServiceUnavailable, "auth.unavailable", nil)
		return nil, false
	}
	if !pkg.BcryptVerify(u.Password, password) {
		finish(verificationFailed)
		s.audit(c, action, "")
		fail(c, http.StatusBadRequest, failureCode, nil)
		return nil, false
	}
	finish(verificationPassed)
	return &u, true
}

func (s *Server) registerAuthRoutes() {
	g := s.r.Group("/api/auth", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	// 状态查询
	g.GET("/status", func(c *gin.Context) {
		var cnt int64
		if err := s.db.Model(&model.User{}).Count(&cnt).Error; err != nil {
			fail(c, http.StatusServiceUnavailable, "auth.unavailable", nil)
			return
		}
		sess := s.auth.Current(c)
		c.JSON(http.StatusOK, gin.H{
			"initialized": cnt > 0,
			"loggedIn":    sess != nil,
			"username": func() any {
				if sess != nil {
					return sess.Username
				}
				return nil
			}(),
		})
	})
	// 首次初始化管理员（加锁防并发竞态重复初始化）
	g.POST("/init", func(c *gin.Context) {
		limitBody(c, maxAuthBody)
		initMu.Lock()
		defer initMu.Unlock()
		var cnt int64
		if err := s.db.Model(&model.User{}).Count(&cnt).Error; err != nil {
			fail(c, http.StatusServiceUnavailable, "auth.unavailable", nil)
			return
		}
		if cnt > 0 {
			fail(c, http.StatusBadRequest, "auth.already_initialized", nil)
			return
		}
		var req struct{ Username, Password string }
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Username) < 2 || len(req.Password) < 8 {
			fail(c, http.StatusBadRequest, "auth.invalid_credentials_format", nil)
			return
		}
		hash, ok := hashNewPassword(c, req.Password)
		if !ok {
			return
		}
		u := model.User{Username: req.Username, Password: hash}
		if err := s.db.Create(&u).Error; err != nil {
			fail(c, http.StatusInternalServerError, "auth.create_user_failed", nil)
			return
		}
		s.auth.Login(c, u.ID, u.Username, u.Password)
		s.audit(c, "auth.init", i18n.L("audit.auth_init", map[string]any{"user": u.Username}))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 登录
	g.POST("/login", func(c *gin.Context) {
		limitBody(c, maxAuthBody)
		var req struct{ Username, Password string }
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		ip := c.ClientIP()
		finish := s.logins.reserve("ip:"+ip, "ipu:"+ip+":"+pkg.SHA256Hex(strings.ToLower(req.Username)))
		if finish == nil {
			fail(c, http.StatusTooManyRequests, "auth.too_many_attempts", nil)
			return
		}
		var u model.User
		err := s.db.Where("username = ?", req.Username).First(&u).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			finish(verificationUnavailable)
			fail(c, http.StatusServiceUnavailable, "auth.unavailable", nil)
			return
		}
		if err != nil || !pkg.BcryptVerify(u.Password, req.Password) {
			limited := finish(verificationFailed)
			// 不持久化未验证的用户名、密码或请求体；每个窗口只记录一次限速事件。
			s.audit(c, "auth.login-failed", "")
			if limited {
				s.audit(c, "auth.login-limited", "")
				if s.Security != nil {
					s.Security.PublishAttack("面板登录爆破", "warn", ip,
						"同一来源登录失败过多触发限速（每分钟 8 次），来源 IP "+ip)
				}
			}
			fail(c, http.StatusUnauthorized, "auth.invalid_credentials", nil)
			return
		}
		finish(verificationPassed)
		s.auth.Login(c, u.ID, u.Username, u.Password)
		s.audit(c, "auth.login", u.Username)
		c.JSON(http.StatusOK, gin.H{"ok": true, "username": u.Username})
	})
	g.POST("/logout", func(c *gin.Context) {
		s.auth.Logout(c)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 修改密码（需登录）：更新哈希后吊销该用户全部旧会话（旧凭据签发的
	// 会话即刻失效），并为当前设备重签新会话，避免改密码后自己被登出。
	protected := g.Group("", s.auth.Require())
	protected.POST("/change-password", func(c *gin.Context) {
		limitBody(c, maxAuthBody)
		var req struct{ Old, New string }
		if err := c.ShouldBindJSON(&req); err != nil || len(req.New) < 8 {
			fail(c, http.StatusBadRequest, "auth.new_password_too_short", nil)
			return
		}
		u, ok := s.verifyAccountChange(c, req.Old, "auth.old_password_incorrect", "auth.change-password-failed")
		if !ok {
			return
		}
		newHash, ok := hashNewPassword(c, req.New)
		if !ok {
			return
		}
		// 不允许已经失效的旧密码在并发改密时覆盖新凭据。
		result := s.db.Model(u).Where("password = ?", u.Password).Update("password", newHash)
		if result.Error != nil {
			fail(c, http.StatusInternalServerError, "auth.update_password_failed", nil)
			return
		}
		if result.RowsAffected != 1 {
			fail(c, http.StatusConflict, "auth.update_password_failed", nil)
			return
		}
		s.auth.RevokeAllForUser(u.ID)
		s.auth.Login(c, u.ID, u.Username, newHash)
		s.audit(c, "auth.change-password", u.Username)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	// 修改用户名（需登录；需密码确认）
	protected.POST("/change-username", func(c *gin.Context) {
		limitBody(c, maxAuthBody)
		var req struct{ Username, Password string }
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Username) < 2 || len(req.Username) > 64 {
			fail(c, http.StatusBadRequest, "auth.username_invalid_length", nil)
			return
		}
		u, ok := s.verifyAccountChange(c, req.Password, "auth.password_incorrect", "auth.change-username-failed")
		if !ok {
			return
		}
		var cnt int64
		if err := s.db.Model(&model.User{}).Where("username = ? AND id <> ?", req.Username, u.ID).Count(&cnt).Error; err != nil {
			fail(c, http.StatusServiceUnavailable, "auth.unavailable", nil)
			return
		}
		if cnt > 0 {
			fail(c, http.StatusBadRequest, "auth.username_exists", nil)
			return
		}
		old := u.Username
		result := s.db.Model(u).Where("password = ?", u.Password).Update("username", req.Username)
		if result.Error != nil || result.RowsAffected != 1 {
			fail(c, http.StatusInternalServerError, "auth.update_username_failed", nil)
			return
		}
		s.auth.UpdateUsername(u.ID, req.Username)
		s.audit(c, "auth.change-username", old+" → "+req.Username)
		c.JSON(http.StatusOK, gin.H{"ok": true, "username": req.Username})
	})
}

// audit 记录审计日志。
func (s *Server) audit(c *gin.Context, action, detail string) {
	s.db.Create(&model.AuditLog{Time: timeNow(), Action: action, Detail: detail, IP: c.ClientIP()})
}

func timeNow() time.Time { return pkg.Now() }
