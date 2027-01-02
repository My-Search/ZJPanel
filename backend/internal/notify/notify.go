// Package notify 统一通知服务：站内信（DB 持久化）+ WS 实时广播 + 多渠道路由。
// 渠道：站内信始终记录；邮件、企业微信、钉钉、飞书按「渠道 × 消息类型」订阅投递。
// 生产者两类：① 面板事件总线主题（Start 中订阅并渲染标题/级别）；
// ② 核心模块与插件直接调用 Send（插件经 SDK 的 ctx.Notify）。
package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

const (
	keySMTPHost      = "notify.smtp.host"
	keySMTPPort      = "notify.smtp.port"
	keySMTPUser      = "notify.smtp.user"
	keySMTPPass      = "notify.smtp.pass"
	keySMTPFromAddr  = "notify.smtp.from_addr"
	keySMTPFromAlias = "notify.smtp.alias"
	keySMTPFrom      = "notify.smtp.from"
	keyRcpt          = "notify.rcpt"
	keySubs          = "notify.subs"

	keyWeComWebhook    = "notify.wecom.webhook"
	keyDingTalkWebhook = "notify.dingtalk.webhook"
	keyDingTalkSecret  = "notify.dingtalk.secret"
	keyFeishuWebhook   = "notify.feishu.webhook"
	keyFeishuSecret    = "notify.feishu.secret"

	maxTitleRunes = 200
	maxBodyRunes  = 4000
)

// TypeDef 通知类型声明（内置类型或插件声明）。Key 为最终类型名：
// 内置类型如 cert.failed，插件类型为 "<插件ID>.<声明key>"。
type TypeDef struct {
	Key         string `json:"key"`
	Source      string `json:"source"`
	SourceName  string `json:"sourceName,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Level       string `json:"level"`
	Default     bool   `json:"default"`
	Legacy      bool   `json:"legacy,omitempty"`
}

var builtinTypeDefs = []TypeDef{
	{Key: "cert.issued", Source: "core", SourceName: "ZJPanel", Title: "证书签发成功", Description: "证书签发或续期成功后通知", Level: "info"},
	{Key: "cert.expiring", Source: "core", SourceName: "ZJPanel", Title: "证书即将到期", Description: "证书临近过期时通知", Level: "warn"},
	{Key: "cert.failed", Source: "core", SourceName: "ZJPanel", Title: "证书续期失败", Description: "证书申请或续期任务失败时通知", Level: "error"},
	{Key: "sitecheck.down", Source: "core", SourceName: "ZJPanel", Title: "站点探测异常", Description: "站点无法访问时通知", Level: "error"},
	{Key: "sitecheck.up", Source: "core", SourceName: "ZJPanel", Title: "站点已恢复", Description: "站点从异常恢复可用时通知", Level: "info"},
	{Key: "sitecheck.cert_expiring", Source: "core", SourceName: "ZJPanel", Title: "站点证书即将到期", Description: "站点证书临近过期时通知", Level: "warn"},
	{Key: "cron.failed", Source: "core", SourceName: "ZJPanel", Title: "定时任务失败", Description: "定时任务执行失败时通知", Level: "error"},
	{Key: "panel.update", Source: "core", SourceName: "ZJPanel", Title: "面板新版本", Description: "发现可用的面板新版本时通知", Level: "info"},
	{Key: "backup.done", Source: "core", SourceName: "ZJPanel", Title: "备份任务", Description: "备份失败或定时备份完成时通知", Level: "info"},
	{Key: "security.alert", Source: "core", SourceName: "ZJPanel", Title: "安全告警", Description: "安全中心检测到异常或处置动作时通知", Level: "warn"},
	{Key: "waf.alert", Source: "core", SourceName: "ZJPanel", Title: "WAF 告警", Description: "WAF 命中高危规则时通知", Level: "warn"},
	{Key: "opsagent.inspect", Source: "core", SourceName: "ZJPanel", Title: "巡检异常", Description: "运维智能体定时巡检未能执行时通知", Level: "warn"},
	{Key: "opsagent.throttle", Source: "core", SourceName: "ZJPanel", Title: "事件处理限流", Description: "后台会话达到上限或事件队列已满时通知", Level: "warn"},
	{Key: "mcp.manual", Source: "core", SourceName: "ZJPanel", Title: "手动通知", Description: "通过 MCP 工具 panel_notify 发出的自定义通知", Level: "info"},
}

// BuiltinTypes 内置消息类型列表（兼容旧调用方）。
var BuiltinTypes = func() []string {
	out := make([]string, 0, len(builtinTypeDefs))
	for _, d := range builtinTypeDefs {
		out = append(out, d.Key)
	}
	return out
}()

// Input 一次通知的内容；Level 为 info|warn|error（空取 info）。
type Input struct {
	Type  string
	Level string
	Title string
	Body  string
}

type Service struct {
	db     *gorm.DB
	box    *pkg.SecretBox
	hub    *ws.Hub
	bus    *bus.Bus
	client *http.Client

	channels map[string]Channel

	declMu sync.Mutex
	typeFn func(i18n.Locale) []TypeDef

	seen sync.Map
}

func New(db *gorm.DB, box *pkg.SecretBox, hub *ws.Hub, eventBus *bus.Bus) *Service {
	s := &Service{
		db: db, box: box, hub: hub, bus: eventBus,
		client:   &http.Client{Timeout: 10 * time.Second},
		channels: map[string]Channel{},
	}
	s.channels[ChannelEmail] = &emailChannel{s: s}
	s.channels[ChannelWeCom] = &wecomChannel{s: s}
	s.channels[ChannelDingTalk] = &dingTalkChannel{s: s}
	s.channels[ChannelFeishu] = &feishuChannel{s: s}
	s.channels[ChannelWebhook] = &webhookChannel{s: s}
	return s
}

// SetTypeProvider 注入插件通知类型声明来源（须在 StartAll 之前调用）。
// 通知服务不直接依赖插件管理器，避免包循环依赖。
func (s *Service) SetTypeProvider(fn func(i18n.Locale) []TypeDef) {
	s.declMu.Lock()
	s.typeFn = fn
	s.declMu.Unlock()
	s.migrateLegacyWebhookPlugin()
}

func (s *Service) getTypeProvider() func(i18n.Locale) []TypeDef {
	s.declMu.Lock()
	defer s.declMu.Unlock()
	return s.typeFn
}

// SettingsDTO 通知设置视图：渠道配置只回「是否已配置」，密钥/Webhook 不回明文。
type SettingsDTO struct {
	SMTPHost           string                     `json:"smtpHost"`
	SMTPPort           int                        `json:"smtpPort"`
	SMTPUser           string                     `json:"smtpUser"`
	HasPass            bool                       `json:"hasPass"`
	SMTPFrom           string                     `json:"smtpFrom"`
	SMTPFromAlias      string                     `json:"smtpFromAlias"`
	Rcpt               string                     `json:"rcpt"`
	HasWeComWebhook    bool                       `json:"hasWeComWebhook"`
	HasDingTalkWebhook bool                       `json:"hasDingTalkWebhook"`
	HasDingTalkSecret  bool                       `json:"hasDingTalkSecret"`
	HasFeishuWebhook   bool                       `json:"hasFeishuWebhook"`
	HasFeishuSecret    bool                       `json:"hasFeishuSecret"`
	WebhookTargets     []WebhookTargetDTO         `json:"webhookTargets"`
	Subs               map[string]map[string]bool `json:"subs"`
	Types              []TypeDef                  `json:"types"`
	Channels           []string                   `json:"channels"`
}

// SettingsInput 保存通知设置的入参。Webhook/Secret 留空表示沿用旧值，
// Clear* 为 true 时清除已保存的值。
type SettingsInput struct {
	SMTPHost      string
	SMTPPort      int
	SMTPUser      string
	SMTPPass      string
	SMTPFrom      string
	SMTPFromAlias string
	Rcpt          string

	WeComWebhook         string
	ClearWeComWebhook    bool
	DingTalkWebhook      string
	ClearDingTalkWebhook bool
	DingTalkSecret       string
	ClearDingTalkSecret  bool
	FeishuWebhook        string
	ClearFeishuWebhook   bool
	FeishuSecret         string
	ClearFeishuSecret    bool

	WebhookTargets []WebhookTargetInput
	Subs           map[string]map[string]bool
}

func normalizeLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "warn", "warning":
		return "warn"
	case "error", "critical", "fatal":
		return "error"
	default:
		return "info"
	}
}

// Send 记录站内信 → WS 广播 → 按「渠道 × 类型」订阅异步外发（失败只记日志）。
// 订阅解析：管理员显式设置优先，否则使用类型声明的 Default；未声明类型默认不外发。
func (s *Service) Send(source string, in Input) {
	in.Type = strings.TrimSpace(in.Type)
	in.Title = truncateRunes(strings.TrimSpace(in.Title), maxTitleRunes)
	in.Body = truncateRunes(strings.TrimSpace(in.Body), maxBodyRunes)
	if in.Type == "" || in.Title == "" {
		return
	}
	if utf8.RuneCountInString(in.Type) > 128 {
		in.Type = truncateRunes(in.Type, 128)
	}
	level := normalizeLevel(in.Level)
	n := model.Notification{
		Type: in.Type, Level: level, Title: in.Title, Body: in.Body,
		Source: source, CreatedAt: time.Now(),
	}
	if err := s.db.Create(&n).Error; err != nil {
		slog.Error("通知落库失败", "err", err)
		return
	}
	if s.hub != nil {
		if b, err := json.Marshal(n); err == nil {
			s.hub.Broadcast("notify", b)
		}
	}
	defaultOn := s.typeDefault(in.Type)
	subs := s.loadSubs()
	msg := message{Type: in.Type, Level: level, Title: in.Title, Body: in.Body, Source: source, At: n.CreatedAt}
	for _, id := range ExternalChannels {
		if !resolveSub(subs, id, in.Type, defaultOn) {
			continue
		}
		ch := s.channels[id]
		if ch == nil || !s.channelConfigured(id) {
			continue
		}
		go func(id string, ch Channel) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := ch.Send(ctx, msg); err != nil {
				slog.Error("通知渠道发送失败", "channel", id, "type", msg.Type, "source", msg.Source, "err", err)
			}
		}(id, ch)
	}
}

func resolveSub(subs map[string]map[string]bool, channel, typ string, def bool) bool {
	if m := subs[channel]; m != nil {
		if v, ok := m[typ]; ok {
			return v
		}
	}
	return def
}

// List 站内信列表（新→旧）。scope: all 全部 / unread 仅未读 / read 仅已读。
func (s *Service) List(limit int, scope string) []model.Notification {
	if limit < 1 || limit > 500 {
		limit = 50
	}
	q := s.db.Order("id DESC").Limit(limit)
	switch scope {
	case "unread":
		q = q.Where("read_at IS NULL")
	case "read":
		q = q.Where("read_at IS NOT NULL")
	}
	out := []model.Notification{}
	_ = q.Find(&out).Error
	return out
}

// Unread 未读计数。
func (s *Service) Unread() int64 {
	var n int64
	_ = s.db.Model(&model.Notification{}).Where("read_at IS NULL").Count(&n).Error
	return n
}

// MarkRead 标记已读；ids 为空且 all=true 时全部已读。
func (s *Service) MarkRead(ids []uint, all bool) {
	q := s.db.Model(&model.Notification{}).Where("read_at IS NULL")
	if !all && len(ids) > 0 {
		q = q.Where("id IN ?", ids)
	} else if !all {
		return
	}
	_ = q.Update("read_at", time.Now()).Error
}

// Prune 清理 30 天前的通知。
func (s *Service) Prune() {
	if err := s.db.Where("created_at < ?", time.Now().AddDate(0, 0, -30)).Delete(&model.Notification{}).Error; err != nil {
		slog.Error("通知清理失败", "err", err)
	}
}

// Start 订阅面板事件主题（防抖 5 分钟）并启动每日过期清理。
func (s *Service) Start() {
	wrap := func(topic, level, title, body string) {
		stateChange := topic == "sitecheck.down" || topic == "sitecheck.up"
		if !stateChange && !s.dedup(topic+"|"+title) {
			return
		}
		s.Send("core", Input{Type: topic, Level: level, Title: title, Body: body})
	}
	s.bus.Subscribe("cert.failed", func(p map[string]any) {
		wrap("cert.failed", "error",
			i18n.L("notify.cert.failed.title", nil),
			i18n.L("notify.cert.failed.body", map[string]any{
				"taskId": fmt.Sprint(p["taskId"]),
				"error":  i18n.Detail(i18n.LastSeen(), fmt.Sprint(p["error"])),
			}))
	})
	s.bus.Subscribe("cert.expiring", func(p map[string]any) {
		wrap("cert.expiring", "warn",
			i18n.L("notify.cert.expiring.title", map[string]any{"days": fmt.Sprint(p["daysLeft"])}),
			i18n.L("notify.cert.expiring.body", map[string]any{"domains": fmt.Sprint(p["domains"])}))
	})
	s.bus.Subscribe("cert.issued", func(p map[string]any) {
		wrap("cert.issued", "info",
			i18n.L("notify.cert.issued.title", nil),
			i18n.L("notify.cert.issued.body", map[string]any{
				"domains":  fmt.Sprint(p["domains"]),
				"notAfter": fmt.Sprint(p["notAfter"]),
			}))
	})
	s.bus.Subscribe("sitecheck.down", func(p map[string]any) {
		wrap("sitecheck.down", "error",
			i18n.L("notify.sitecheck.down.title", map[string]any{"domain": fmt.Sprint(p["domain"])}),
			i18n.L("notify.sitecheck.down.body", map[string]any{
				"error": i18n.Detail(i18n.LastSeen(), fmt.Sprint(p["error"])),
			}))
	})
	s.bus.Subscribe("sitecheck.up", func(p map[string]any) {
		if ok, _ := p["notifyRecovery"].(bool); !ok {
			return
		}
		wrap("sitecheck.up", "info",
			i18n.L("notify.sitecheck.up.title", map[string]any{"domain": fmt.Sprint(p["domain"])}),
			i18n.L("notify.sitecheck.up.body", map[string]any{"domain": fmt.Sprint(p["domain"])}))
	})
	s.bus.Subscribe("sitecheck.cert_expiring", func(p map[string]any) {
		wrap("sitecheck.cert_expiring", "warn",
			i18n.L("notify.sitecheck.cert.title", map[string]any{
				"domain": fmt.Sprint(p["domain"]), "days": fmt.Sprint(p["daysLeft"]),
			}),
			i18n.L("notify.sitecheck.cert.body", map[string]any{
				"domain": fmt.Sprint(p["domain"]), "days": fmt.Sprint(p["daysLeft"]),
			}))
	})
	s.bus.Subscribe("backup.done", func(p map[string]any) {
		ok, _ := p["ok"].(bool)
		trigger, _ := p["trigger"].(string)
		kind, _ := p["kind"].(string)
		name, _ := p["name"].(string)
		errStr, _ := p["error"].(string)
		if !ok {
			wrap("backup.done", "error",
				i18n.L("notify.backup.failed.title", map[string]any{"kind": kind}),
				i18n.L("notify.backup.failed.body", map[string]any{
					"name": name, "error": i18n.Detail(i18n.LastSeen(), errStr),
				}))
			return
		}
		if trigger == "schedule" {
			wrap("backup.done", "info",
				i18n.L("notify.backup.done.title", nil),
				i18n.L("notify.backup.done.body", map[string]any{"name": name, "kind": kind}))
		}
	})
	go func() {
		for {
			time.Sleep(24 * time.Hour)
			s.Prune()
		}
	}()
}

func (s *Service) dedup(key string) bool {
	now := time.Now()
	if v, ok := s.seen.Load(key); ok && now.Sub(v.(time.Time)) < 5*time.Minute {
		return false
	}
	s.seen.Store(key, now)
	return true
}

// ---- 订阅与类型声明 ----

func (s *Service) loadSubs() map[string]map[string]bool {
	raw := s.getSetting(keySubs)
	out := map[string]map[string]bool{}
	if raw == "" {
		return out
	}
	var v2 map[string]map[string]bool
	if err := json.Unmarshal([]byte(raw), &v2); err == nil {
		for ch, m := range v2 {
			if len(m) > 0 {
				out[ch] = m
			}
		}
		return out
	}
	var legacy map[string]bool
	if err := json.Unmarshal([]byte(raw), &legacy); err == nil && len(legacy) > 0 {
		out[ChannelEmail] = map[string]bool{}
		for typ, v := range legacy {
			out[ChannelEmail][typ] = v
		}
	}
	return out
}

func normalizeTypeDef(d TypeDef) TypeDef {
	d.Key = strings.TrimSpace(d.Key)
	d.Source = strings.TrimSpace(d.Source)
	if d.Source == "" {
		d.Source = "legacy"
	}
	if d.SourceName == "" {
		d.SourceName = d.Source
	}
	if d.Title == "" {
		d.Title = d.Key
	}
	d.Level = normalizeLevel(d.Level)
	return d
}

func (s *Service) collectTypes(loc i18n.Locale, provider func(i18n.Locale) []TypeDef) []TypeDef {
	out := make([]TypeDef, 0, len(builtinTypeDefs))
	seen := map[string]bool{}
	for _, d := range builtinTypeDefs {
		d.Title = i18n.TOr(loc, "notify.type."+d.Key+".title", nil, d.Title)
		d.Description = i18n.TOr(loc, "notify.type."+d.Key+".description", nil, d.Description)
		out = append(out, d)
		seen[d.Key] = true
	}
	if provider != nil {
		for _, d := range provider(loc) {
			d = normalizeTypeDef(d)
			if d.Key == "" || seen[d.Key] {
				continue
			}
			seen[d.Key] = true
			out = append(out, d)
		}
	}
	var rows []struct {
		Type   string
		Source string
	}
	_ = s.db.Model(&model.Notification{}).Select("type, source").Group("type, source").Order("type").Scan(&rows).Error
	for _, r := range rows {
		if r.Type == "" || seen[r.Type] {
			continue
		}
		src := r.Source
		if src == "" {
			src = "legacy"
		}
		out = append(out, TypeDef{
			Key: r.Type, Source: src, SourceName: src, Title: r.Type,
			Level: "info", Default: false, Legacy: true,
		})
		seen[r.Type] = true
	}
	return out
}

// TypeDefs 返回当前全部可订阅通知类型（内置 + 插件声明 + 历史兼容类型）。
func (s *Service) TypeDefs(loc i18n.Locale) []TypeDef {
	return s.collectTypes(loc, s.getTypeProvider())
}

func (s *Service) typeDefault(typ string) bool {
	for _, d := range builtinTypeDefs {
		if d.Key == typ {
			return d.Default
		}
	}
	if provider := s.getTypeProvider(); provider != nil {
		for _, d := range provider("") {
			if d.Key == typ {
				return d.Default
			}
		}
	}
	return false
}

// ---- 渠道配置存取 ----

func (s *Service) getSetting(key string) string {
	return getSettingDB(s.db, key)
}

func getSettingDB(db *gorm.DB, key string) string {
	var v model.Setting
	if err := db.Where("key = ?", key).First(&v).Error; err != nil {
		return ""
	}
	return v.Value
}

func (s *Service) setSetting(key, value string) error {
	return setSettingDB(s.db, key, value)
}

func setSettingDB(db *gorm.DB, key, value string) error {
	var rec model.Setting
	if err := db.Where("key = ?", key).First(&rec).Error; err != nil {
		return db.Create(&model.Setting{Key: key, Value: value}).Error
	}
	return db.Model(&rec).Update("value", value).Error
}

func (s *Service) openSecret(ctx, key string) string {
	enc := s.getSetting(key)
	if enc == "" {
		return ""
	}
	v, err := s.box.OpenCtx(ctx, enc)
	if err != nil {
		slog.Error("通知配置解密失败", "key", key, "err", err)
		return ""
	}
	return v
}

func (s *Service) channelConfigured(id string) bool {
	switch id {
	case ChannelEmail:
		return s.loadMailConfig() != nil
	case ChannelWeCom:
		return s.openSecret(pkg.CtxNotifyWeComHook, keyWeComWebhook) != ""
	case ChannelDingTalk:
		return s.openSecret(pkg.CtxNotifyDingHook, keyDingTalkWebhook) != ""
	case ChannelFeishu:
		return s.openSecret(pkg.CtxNotifyFeishuHook, keyFeishuWebhook) != ""
	case ChannelWebhook:
		targets, err := s.loadWebhookTargets()
		if err != nil {
			return false
		}
		for _, t := range targets {
			if t.Enabled {
				return true
			}
		}
	}
	return false
}

// ---- 邮件配置 ----

type mailConfig struct {
	host, user, pass, fromAddr, fromAlias, rcpt string
	port                                        int
	subs                                        map[string]bool
}

func (s *Service) loadMailConfig() *mailConfig {
	host, rcpt := s.getSetting(keySMTPHost), s.getSetting(keyRcpt)
	if host == "" || rcpt == "" {
		return nil
	}
	port := 465
	_, _ = fmt.Sscanf(s.getSetting(keySMTPPort), "%d", &port)
	pass, _ := s.box.OpenCtx(pkg.CtxSMTPPass, s.getSetting(keySMTPPass))

	user := s.getSetting(keySMTPUser)
	legacyFrom := s.getSetting(keySMTPFrom)
	fromAddr, fromAlias := s.getSetting(keySMTPFromAddr), s.getSetting(keySMTPFromAlias)
	if fromAddr == "" && strings.Contains(legacyFrom, "@") {
		fromAddr = legacyFrom
	}
	if fromAlias == "" && legacyFrom != "" && !strings.Contains(legacyFrom, "@") {
		fromAlias = legacyFrom
	}
	if fromAlias == "" {
		fromAlias = "ZJPanel"
	}
	if fromAddr == "" {
		fromAddr = user
	}
	return &mailConfig{
		host: host, port: port, user: user, pass: pass,
		fromAddr: fromAddr, fromAlias: fromAlias, rcpt: rcpt,
	}
}

// ---- 设置读写（供 HTTP 层调用） ----

// Settings 读当前配置、显式订阅覆盖与类型声明（标题/描述按 loc 本地化）。
func (s *Service) Settings(loc i18n.Locale) SettingsDTO {
	port := 465
	_, _ = fmt.Sscanf(s.getSetting(keySMTPPort), "%d", &port)
	alias := s.getSetting(keySMTPFromAlias)
	if alias == "" {
		if legacy := s.getSetting(keySMTPFrom); legacy != "" && !strings.Contains(legacy, "@") {
			alias = legacy
		} else {
			alias = "ZJPanel"
		}
	}
	return SettingsDTO{
		SMTPHost: s.getSetting(keySMTPHost), SMTPPort: port, SMTPUser: s.getSetting(keySMTPUser),
		HasPass:  s.getSetting(keySMTPPass) != "",
		SMTPFrom: s.getSetting(keySMTPFromAddr), SMTPFromAlias: alias,
		Rcpt:               s.getSetting(keyRcpt),
		HasWeComWebhook:    s.getSetting(keyWeComWebhook) != "",
		HasDingTalkWebhook: s.getSetting(keyDingTalkWebhook) != "",
		HasDingTalkSecret:  s.getSetting(keyDingTalkSecret) != "",
		HasFeishuWebhook:   s.getSetting(keyFeishuWebhook) != "",
		HasFeishuSecret:    s.getSetting(keyFeishuSecret) != "",
		WebhookTargets:     s.webhookTargetViews(),
		Subs:               s.loadSubs(),
		Types:              s.TypeDefs(loc),
		Channels:           append([]string(nil), ExternalChannels...),
	}
}

// SaveSettings 保存渠道配置与订阅覆盖；显式值与声明默认值相同的项不落库，
// 这样插件升级调整默认值后，未自定义过的用户能自动跟随新默认。
func (s *Service) SaveSettings(in SettingsInput) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		return s.saveSettings(tx, in)
	})
}

func (s *Service) saveSettings(tx *gorm.DB, in SettingsInput) error {
	if err := s.saveWebhookTargetsDB(tx, in.WebhookTargets); err != nil {
		return err
	}
	port := in.SMTPPort
	if port < 1 || port > 65535 {
		port = 465
	}
	vals := []struct{ k, v string }{
		{keySMTPHost, in.SMTPHost}, {keySMTPPort, fmt.Sprintf("%d", port)},
		{keySMTPUser, in.SMTPUser}, {keySMTPFromAddr, in.SMTPFrom},
		{keySMTPFromAlias, in.SMTPFromAlias}, {keyRcpt, in.Rcpt},
	}
	for _, kv := range vals {
		if err := setSettingDB(tx, kv.k, kv.v); err != nil {
			return err
		}
	}
	if in.SMTPPass != "" {
		enc, err := s.box.SealECtx(pkg.CtxSMTPPass, in.SMTPPass)
		if err != nil {
			return err
		}
		if err := setSettingDB(tx, keySMTPPass, enc); err != nil {
			return err
		}
	}
	apply := func(key, secretCtx, raw string, clear bool, isURL bool) error {
		if clear {
			return setSettingDB(tx, key, "")
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil
		}
		if isURL {
			if err := validateWebhookURL(raw); err != nil {
				return i18n.E("notify.invalid_webhook", nil)
			}
		}
		if len(raw) > 2048 {
			raw = raw[:2048]
		}
		enc, err := s.box.SealECtx(secretCtx, raw)
		if err != nil {
			return err
		}
		return setSettingDB(tx, key, enc)
	}
	if err := apply(keyWeComWebhook, pkg.CtxNotifyWeComHook, in.WeComWebhook, in.ClearWeComWebhook, true); err != nil {
		return err
	}
	if err := apply(keyDingTalkWebhook, pkg.CtxNotifyDingHook, in.DingTalkWebhook, in.ClearDingTalkWebhook, true); err != nil {
		return err
	}
	if err := apply(keyDingTalkSecret, pkg.CtxNotifyDingSecret, in.DingTalkSecret, in.ClearDingTalkSecret, false); err != nil {
		return err
	}
	if err := apply(keyFeishuWebhook, pkg.CtxNotifyFeishuHook, in.FeishuWebhook, in.ClearFeishuWebhook, true); err != nil {
		return err
	}
	if err := apply(keyFeishuSecret, pkg.CtxNotifyFeishuSec, in.FeishuSecret, in.ClearFeishuSecret, false); err != nil {
		return err
	}

	defs := map[string]TypeDef{}
	for _, d := range s.TypeDefs("") {
		defs[d.Key] = d
	}
	normalized := map[string]map[string]bool{}
	for ch, m := range in.Subs {
		if !slices.Contains(ExternalChannels, ch) {
			continue
		}
		for typ, val := range m {
			def, ok := defs[typ]
			if !ok || val == def.Default {
				continue
			}
			if normalized[ch] == nil {
				normalized[ch] = map[string]bool{}
			}
			normalized[ch][typ] = val
		}
	}
	b, _ := json.Marshal(normalized)
	return setSettingDB(tx, keySubs, string(b))
}

// TestChannel 按当前配置向指定渠道发送一条测试消息（渠道为空按邮件处理）。
func (s *Service) TestChannel(loc i18n.Locale, channel string) error {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		channel = ChannelEmail
	}
	title := i18n.T(loc, "notify.test.title", nil)
	body := i18n.T(loc, "notify.test.body", nil)
	if channel == ChannelEmail {
		cfg := s.loadMailConfig()
		if cfg == nil {
			return i18n.E("notify.test.missing_config.email", nil)
		}
		return pkg.SendMail(cfg.host, cfg.port, cfg.user, cfg.pass, cfg.fromAlias, cfg.fromAddr, cfg.rcpt, title, body)
	}
	ch := s.channels[channel]
	if ch == nil {
		return i18n.E("notify.channel.unknown", map[string]any{"channel": channel})
	}
	if !s.channelConfigured(channel) {
		return i18n.E("notify.test.missing_config."+channel, nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return ch.Send(ctx, message{Type: "notify.test", Level: "info", Title: title, Body: body, Source: "core", At: time.Now()})
}

// SendTest 兼容旧调用：向邮件渠道发送测试邮件。
func (s *Service) SendTest(loc i18n.Locale) error {
	return s.TestChannel(loc, ChannelEmail)
}
