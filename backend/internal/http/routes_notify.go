package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/notify"
)

// registerNotifyRoutes 统一通知：站内信列表/已读 + 渠道配置（SMTP/企业微信/钉钉/飞书）+ 类型订阅 + 测试发送。
func (s *Server) registerNotifyRoutes() {
	g := s.r.Group("/api/notify", s.auth.Require())

	// 站内信列表（新→旧，Limit 模式照审计日志惯例）
	g.GET("/list", func(c *gin.Context) {
		limit := intParam(c.DefaultQuery("limit", "50"))
		scope := c.DefaultQuery("scope", "all")
		// unread=1 / read=1 为兼容简写，优先于 scope
		if c.Query("unread") == "1" {
			scope = "unread"
		}
		if c.Query("read") == "1" {
			scope = "read"
		}
		c.JSON(http.StatusOK, gin.H{"list": s.Notify.List(limit, scope), "unread": s.Notify.Unread()})
	})

	g.GET("/unread", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"unread": s.Notify.Unread()})
	})

	// 标记已读：{ids:[..]} 或 {all:true}
	g.POST("/read", func(c *gin.Context) {
		var req struct {
			IDs []uint `json:"ids"`
			All bool   `json:"all"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		s.Notify.MarkRead(req.IDs, req.All)
		c.JSON(http.StatusOK, gin.H{"ok": true, "unread": s.Notify.Unread()})
	})

	// 通知设置（渠道配置 + 显式订阅覆盖 + 类型声明，按当前语言本地化）
	g.GET("/settings", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Notify.Settings(localeOf(c)))
	})

	g.PUT("/settings", func(c *gin.Context) {
		var req struct {
			SMTPHost      string `json:"smtpHost"`
			SMTPPort      int    `json:"smtpPort"`
			SMTPUser      string `json:"smtpUser"`
			SMTPPass      string `json:"smtpPass"` // 留空沿用旧密码
			SMTPFrom      string `json:"smtpFrom"`
			SMTPFromAlias string `json:"smtpFromAlias"`
			Rcpt          string `json:"rcpt"`

			WeComWebhook         string                      `json:"wecomWebhook"`
			ClearWeComWebhook    bool                        `json:"clearWeComWebhook"`
			DingTalkWebhook      string                      `json:"dingTalkWebhook"`
			ClearDingTalkWebhook bool                        `json:"clearDingTalkWebhook"`
			DingTalkSecret       string                      `json:"dingTalkSecret"`
			ClearDingTalkSecret  bool                        `json:"clearDingTalkSecret"`
			FeishuWebhook        string                      `json:"feishuWebhook"`
			ClearFeishuWebhook   bool                        `json:"clearFeishuWebhook"`
			FeishuSecret         string                      `json:"feishuSecret"`
			ClearFeishuSecret    bool                        `json:"clearFeishuSecret"`
			WebhookTargets       []notify.WebhookTargetInput `json:"webhookTargets"`

			Subs map[string]map[string]bool `json:"subs"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		in := notify.SettingsInput{
			SMTPHost: req.SMTPHost, SMTPPort: req.SMTPPort, SMTPUser: req.SMTPUser, SMTPPass: req.SMTPPass,
			SMTPFrom: req.SMTPFrom, SMTPFromAlias: req.SMTPFromAlias, Rcpt: req.Rcpt,
			WeComWebhook: req.WeComWebhook, ClearWeComWebhook: req.ClearWeComWebhook,
			DingTalkWebhook: req.DingTalkWebhook, ClearDingTalkWebhook: req.ClearDingTalkWebhook,
			DingTalkSecret: req.DingTalkSecret, ClearDingTalkSecret: req.ClearDingTalkSecret,
			FeishuWebhook: req.FeishuWebhook, ClearFeishuWebhook: req.ClearFeishuWebhook,
			FeishuSecret: req.FeishuSecret, ClearFeishuSecret: req.ClearFeishuSecret,
			WebhookTargets: req.WebhookTargets,
			Subs:           req.Subs,
		}
		if err := s.Notify.SaveSettings(in); err != nil {
			failErr(c, http.StatusInternalServerError, "notify.settings_save_failed", err)
			return
		}
		s.audit(c, "notify.settings", i18n.L("audit.notify_settings", nil))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 发送渠道测试消息（默认邮件；channel 可为 email/wecom/dingtalk/feishu）
	g.POST("/test", func(c *gin.Context) {
		var req struct {
			Channel string `json:"channel"`
		}
		_ = c.ShouldBindJSON(&req)
		if err := s.Notify.TestChannel(localeOf(c), req.Channel); err != nil {
			failErrWith(c, http.StatusOK, "notify.test_failed", nil, gin.H{"ok": false}, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}
