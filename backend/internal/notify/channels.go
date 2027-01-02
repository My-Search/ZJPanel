package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/pkg"
)

const (
	ChannelInbox    = "inbox"
	ChannelEmail    = "email"
	ChannelWeCom    = "wecom"
	ChannelDingTalk = "dingtalk"
	ChannelFeishu   = "feishu"
	ChannelWebhook  = "webhook"
)

// ExternalChannels 支持按类型订阅的外发渠道（顺序与设置页一致）。
var ExternalChannels = []string{ChannelEmail, ChannelWeCom, ChannelDingTalk, ChannelFeishu, ChannelWebhook}

// message 渠道投递使用的一次通知载荷。
type message struct {
	Type   string
	Level  string
	Title  string
	Body   string
	Source string
	At     time.Time
}

// Channel 外发渠道抽象：每个渠道自己读取配置、拼装载荷并投递。
// 新增渠道时只需实现该接口并注册到 Service.channels，通知中心的分发、
// 订阅开关与类型声明无需改动。
type Channel interface {
	ID() string
	Send(ctx context.Context, m message) error
}

type emailChannel struct{ s *Service }

func (c *emailChannel) ID() string { return ChannelEmail }

func (c *emailChannel) Send(_ context.Context, m message) error {
	cfg := c.s.loadMailConfig()
	if cfg == nil {
		return errors.New("email channel not configured")
	}
	return pkg.SendMail(cfg.host, cfg.port, cfg.user, cfg.pass, cfg.fromAlias, cfg.fromAddr, cfg.rcpt,
		"[ZJPanel] "+m.Title, m.Body)
}

type wecomChannel struct{ s *Service }

func (c *wecomChannel) ID() string { return ChannelWeCom }

func (c *wecomChannel) Send(ctx context.Context, m message) error {
	webhook := c.s.openSecret(pkg.CtxNotifyWeComHook, keyWeComWebhook)
	if webhook == "" {
		return errors.New("wecom webhook not configured")
	}
	return sendWeCom(ctx, c.s.client, webhook, m)
}

func sendWeCom(ctx context.Context, client *http.Client, webhook string, m message) error {
	payload := map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"content": wecomMarkdown(m)},
	}
	var resp struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := postJSON(ctx, client, webhook, payload, &resp); err != nil {
		return err
	}
	if resp.ErrCode != 0 {
		return fmt.Errorf("wecom errcode=%d: %s", resp.ErrCode, resp.ErrMsg)
	}
	return nil
}

// wecomMarkdown 企业微信支持 info/comment/warning 三种颜色，error 与 warn 用 warning。
func wecomMarkdown(m message) string {
	color := "info"
	if m.Level == "warn" || m.Level == "error" {
		color = "warning"
	}
	var b strings.Builder
	b.WriteString("### " + truncateRunes(m.Title, 100) + "\n")
	if body := strings.TrimSpace(m.Body); body != "" {
		fmt.Fprintf(&b, "<font color=\"%s\">%s</font>\n", color, truncateRunes(body, 3000))
	}
	fmt.Fprintf(&b, "> %s · %s · %s", m.Source, m.Type, m.At.Format("2006-01-02 15:04:05"))
	return truncateBytes(b.String(), 4096)
}

type dingTalkChannel struct{ s *Service }

func (c *dingTalkChannel) ID() string { return ChannelDingTalk }

func (c *dingTalkChannel) Send(ctx context.Context, m message) error {
	webhook := c.s.openSecret(pkg.CtxNotifyDingHook, keyDingTalkWebhook)
	if webhook == "" {
		return errors.New("dingtalk webhook not configured")
	}
	secret := c.s.openSecret(pkg.CtxNotifyDingSecret, keyDingTalkSecret)
	return sendDingTalk(ctx, c.s.client, webhook, secret, m, time.Now())
}

// sendDingTalk now 参数用于测试固定签名时间戳。
func sendDingTalk(ctx context.Context, client *http.Client, webhook, secret string, m message, now time.Time) error {
	endpoint := webhook
	if secret != "" {
		ts := strconv.FormatInt(now.UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(ts + "\n" + secret))
		sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint += sep + "timestamp=" + ts + "&sign=" + url.QueryEscape(sign)
	}
	payload := map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"title": truncateRunes(m.Title, 100), "text": dingTalkMarkdown(m)},
	}
	var resp struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := postJSON(ctx, client, endpoint, payload, &resp); err != nil {
		return err
	}
	if resp.ErrCode != 0 {
		return fmt.Errorf("dingtalk errcode=%d: %s", resp.ErrCode, resp.ErrMsg)
	}
	return nil
}

func dingTalkMarkdown(m message) string {
	var b strings.Builder
	b.WriteString("### " + truncateRunes(m.Title, 100) + "\n")
	if body := strings.TrimSpace(m.Body); body != "" {
		b.WriteString("\n" + body + "\n")
	}
	fmt.Fprintf(&b, "\n> %s · %s · %s", m.Source, m.Type, m.At.Format("2006-01-02 15:04:05"))
	return truncateBytes(b.String(), 20000)
}

type feishuChannel struct{ s *Service }

func (c *feishuChannel) ID() string { return ChannelFeishu }

func (c *feishuChannel) Send(ctx context.Context, m message) error {
	webhook := c.s.openSecret(pkg.CtxNotifyFeishuHook, keyFeishuWebhook)
	if webhook == "" {
		return errors.New("feishu webhook not configured")
	}
	secret := c.s.openSecret(pkg.CtxNotifyFeishuSec, keyFeishuSecret)
	return sendFeishu(ctx, c.s.client, webhook, secret, m, time.Now())
}

func sendFeishu(ctx context.Context, client *http.Client, webhook, secret string, m message, now time.Time) error {
	payload := map[string]any{
		"msg_type": "interactive",
		"card":     feishuCard(m),
	}
	if secret != "" {
		ts := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+secret))
		payload["timestamp"] = ts
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := postJSON(ctx, client, webhook, payload, &resp); err != nil {
		return err
	}
	if resp.Code != 0 {
		return fmt.Errorf("feishu code=%d: %s", resp.Code, resp.Msg)
	}
	return nil
}

func feishuCard(m message) map[string]any {
	template := "blue"
	switch m.Level {
	case "warn":
		template = "orange"
	case "error":
		template = "red"
	}
	elements := []any{}
	if body := strings.TrimSpace(m.Body); body != "" {
		elements = append(elements, map[string]any{"tag": "markdown", "content": truncateRunes(body, 8000)})
	}
	elements = append(elements, map[string]any{
		"tag": "note",
		"elements": []any{map[string]any{
			"tag":     "plain_text",
			"content": fmt.Sprintf("%s · %s · %s", m.Source, m.Type, m.At.Format("2006-01-02 15:04:05")),
		}},
	})
	return map[string]any{
		"config": map[string]any{"wide_screen_mode": true},
		"header": map[string]any{
			"template": template,
			"title":    map[string]any{"tag": "plain_text", "content": truncateRunes(m.Title, 100)},
		},
		"elements": elements,
	}
}

func postJSON(ctx context.Context, client *http.Client, endpoint string, payload, out any) error {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateRunes(string(raw), 200))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("invalid response: %w", err)
		}
	}
	return nil
}

// validateWebhookURL 只允许 http/https 地址，避免把非 HTTP 协议写入配置。
func validateWebhookURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid webhook url")
	}
	return nil
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max-1]) + "…"
}

func truncateBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - 3
	for cut > 0 && cut < len(s) && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
