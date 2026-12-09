package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	browserpkg "zjpanel/backend/internal/browser"
)

// registerBrowserRoutes 浏览器扩展桥：扩展出站 WS + 面板「浏览器」页 API。
func (s *Server) registerBrowserRoutes() {
	// 扩展长连接：非浏览器同源页面，凭据在首帧 hello；token 不进 URL，避免进访问日志。
	s.r.GET("/api/browser/ext/ws", func(c *gin.Context) {
		if s.Browser == nil {
			c.String(http.StatusServiceUnavailable, "browser bridge disabled")
			return
		}
		conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		scheme := "http"
		if c.Request.TLS != nil {
			scheme = "https"
		}
		if proto := c.GetHeader("X-Forwarded-Proto"); proto != "" {
			scheme = strings.ToLower(strings.TrimSpace(strings.Split(proto, ",")[0]))
		}
		panelOrigin := scheme + "://" + c.Request.Host
		s.Browser.ServeExtension(conn, c.ClientIP(), c.GetHeader("User-Agent"), panelOrigin)
	})

	g := s.r.Group("/api/browser", s.auth.Require())
	g.Use(func(c *gin.Context) {
		if s.Browser == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "浏览器桥未装配"})
			return
		}
		c.Next()
	})

	// 页面初始/重连快照：Profile、全部标签页（含人工隐藏）与最近活动。
	g.GET("/state", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Browser.State())
	})

	// 生成扩展配对 token（明文只回显一次）。
	g.POST("/profiles", func(c *gin.Context) {
		var req struct {
			Name string `json:"name"`
		}
		_ = c.ShouldBindJSON(&req)
		rec, token, err := s.Browser.Pair(req.Name)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.pair", fmt.Sprintf("profile=%d name=%s", rec.ID, rec.Name))
		c.JSON(http.StatusOK, gin.H{"id": rec.ID, "name": rec.Name, "token": token})
	})

	// 轮换 token：旧扩展连接被断开，需要重新在扩展里填写新 token。
	g.POST("/profiles/:id/token", func(c *gin.Context) {
		token, err := s.Browser.RotateToken(idParam(c))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.pair.rotate", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"token": token})
	})

	g.DELETE("/profiles/:id", func(c *gin.Context) {
		if err := s.Browser.RemoveProfile(idParam(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.pair.remove", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 扩展安装包：构建期 go:embed，运行时按需 zip；不需要前端参与构建。
	g.GET("/extension.zip", func(c *gin.Context) {
		data, err := browserpkg.ExtensionZip()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.Header("Content-Disposition", `attachment; filename="zjpanel-browser-extension.zip"`)
		c.Data(http.StatusOK, "application/zip", data)
	})

	// 人工新增标签页：默认对 Agent 不可见（visible 可显式打开）。
	g.POST("/tabs", func(c *gin.Context) {
		var req struct {
			URL       string `json:"url"`
			ProfileID uint   `json:"profileId"`
			Active    *bool  `json:"active"`
			Visible   bool   `json:"visible"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		active := true
		if req.Active != nil {
			active = *req.Active
		}
		tab, err := s.Browser.OpenTab(req.ProfileID, strings.TrimSpace(req.URL), browserpkg.SourceHuman, req.Visible, active, browserpkg.SourceHuman)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.tab.open", tab.ID+" "+tab.URL)
		c.JSON(http.StatusOK, tab)
	})

	g.POST("/tabs/:id/visibility", func(c *gin.Context) {
		var req struct {
			Visible bool `json:"visible"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		tab, err := s.Browser.SetTabVisible(c.Param("id"), req.Visible, browserpkg.SourceHuman)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.tab.visibility", fmt.Sprintf("%s visible=%t", tab.ID, req.Visible))
		c.JSON(http.StatusOK, tab)
	})

	g.POST("/tabs/:id/activate", func(c *gin.Context) {
		tab, err := s.Browser.ActivateTab(c.Param("id"), 0, browserpkg.SourceHuman)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.tab.activate", tab.ID)
		c.JSON(http.StatusOK, tab)
	})

	g.DELETE("/tabs/:id", func(c *gin.Context) {
		if err := s.Browser.CloseTab(c.Param("id"), 0, browserpkg.SourceHuman); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "browser.tab.close", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 页面预览：fresh=1 触发一次实时截图；否则返回最近缓存。前端 `<img>` 直接使用。
	g.GET("/tabs/:id/preview", func(c *gin.Context) {
		if c.Query("fresh") == "1" {
			_, _ = s.Browser.CapturePreview(c.Param("id")) // 失败时仍可回退到旧帧
		}
		data, mime, ok := s.Browser.Preview(c.Param("id"))
		if !ok {
			c.Status(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Data(http.StatusOK, mime, data)
	})

	// 人工点「刷新画面」：直接返回最新帧序号，前端据此替换 img URL。
	g.POST("/tabs/:id/capture", func(c *gin.Context) {
		seq, err := s.Browser.CapturePreview(c.Param("id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "seq": seq})
	})
}
