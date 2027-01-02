package notify

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/pkg"
)

const (
	keyWebhookTargets  = "notify.webhook.targets"
	maxWebhookTargets  = 20
	maxWebhookSecretLn = 512
)

type webhookTarget struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Secret  string `json:"secret"`
	Enabled bool   `json:"enabled"`
}

type WebhookTargetDTO struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	URLPreview string `json:"urlPreview"`
	Enabled    bool   `json:"enabled"`
	HasSecret  bool   `json:"hasSecret"`
}

type WebhookTargetInput struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Enabled     *bool  `json:"enabled"`
	Secret      string `json:"secret"`
	ClearSecret bool   `json:"clearSecret"`
}

type webhookChannel struct{ s *Service }

func (c *webhookChannel) ID() string { return ChannelWebhook }

func (c *webhookChannel) Send(ctx context.Context, m message) error {
	targets, err := c.s.loadWebhookTargets()
	if err != nil {
		return err
	}
	enabled := make([]webhookTarget, 0, len(targets))
	for _, t := range targets {
		if t.Enabled {
			enabled = append(enabled, t)
		}
	}
	if len(enabled) == 0 {
		return errors.New("webhook channel not configured")
	}

	failures := make([]string, len(enabled))
	var wg sync.WaitGroup
	for i, target := range enabled {
		wg.Add(1)
		go func(i int, target webhookTarget) {
			defer wg.Done()
			if err := sendCustomWebhook(ctx, c.s.client, target, m); err != nil {
				failures[i] = fmt.Sprintf("%s: %v", target.Name, err)
			}
		}(i, target)
	}
	wg.Wait()
	failed := make([]string, 0)
	for _, item := range failures {
		if item != "" {
			failed = append(failed, item)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("webhook delivery failed: %s", strings.Join(failed, "; "))
	}
	return nil
}

func (s *Service) loadWebhookTargets() ([]webhookTarget, error) {
	return s.loadWebhookTargetsDB(s.db)
}

func (s *Service) loadWebhookTargetsDB(db *gorm.DB) ([]webhookTarget, error) {
	raw := getSettingDB(db, keyWebhookTargets)
	if raw == "" {
		return nil, nil
	}
	plain, err := s.box.OpenCtx(pkg.CtxNotifyWebhooks, raw)
	if err != nil {
		return nil, err
	}
	var targets []webhookTarget
	if err := json.Unmarshal([]byte(plain), &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

func (s *Service) storeWebhookTargets(targets []webhookTarget) error {
	return s.storeWebhookTargetsDB(s.db, targets)
}

func (s *Service) storeWebhookTargetsDB(db *gorm.DB, targets []webhookTarget) error {
	plain, err := json.Marshal(targets)
	if err != nil {
		return err
	}
	enc, err := s.box.SealECtx(pkg.CtxNotifyWebhooks, string(plain))
	if err != nil {
		return err
	}
	return setSettingDB(db, keyWebhookTargets, enc)
}

func (s *Service) webhookTargetViews() []WebhookTargetDTO {
	out := make([]WebhookTargetDTO, 0)
	targets, err := s.loadWebhookTargets()
	if err != nil {
		return out
	}
	for _, t := range targets {
		out = append(out, WebhookTargetDTO{
			ID: t.ID, Name: t.Name, URLPreview: maskWebhookURL(t.URL), Enabled: t.Enabled, HasSecret: t.Secret != "",
		})
	}
	return out
}

func (s *Service) saveWebhookTargetsDB(db *gorm.DB, in []WebhookTargetInput) error {
	if in == nil {
		return nil
	}
	if len(in) > maxWebhookTargets {
		return i18n.E("notify.webhook.too_many", map[string]any{"max": maxWebhookTargets})
	}
	existing, err := s.loadWebhookTargetsDB(db)
	if err != nil {
		return err
	}
	byID := make(map[string]webhookTarget, len(existing))
	for _, t := range existing {
		byID[t.ID] = t
	}

	used := make(map[string]bool, len(in))
	next := make([]webhookTarget, 0, len(in))
	for _, item := range in {
		old, found := byID[item.ID]
		if found && used[item.ID] {
			found = false
		}
		id := item.ID
		if !found {
			id = newWebhookTargetID()
		}
		used[id] = true

		rawURL := strings.TrimSpace(item.URL)
		if rawURL == "" {
			if !found {
				return i18n.E("notify.invalid_webhook", nil)
			}
			rawURL = old.URL
		}
		if len(rawURL) > 2048 {
			return i18n.E("notify.invalid_webhook", nil)
		}
		if err := validateWebhookURL(rawURL); err != nil {
			return i18n.E("notify.invalid_webhook", nil)
		}

		secret := ""
		if found {
			secret = old.Secret
		}
		if item.ClearSecret {
			secret = ""
		} else if item.Secret != "" {
			secret = item.Secret
		}
		if len(secret) > maxWebhookSecretLn {
			return errors.New("webhook secret too long")
		}

		enabled := true
		if found {
			enabled = old.Enabled
		}
		if item.Enabled != nil {
			enabled = *item.Enabled
		}
		name := truncateRunes(strings.TrimSpace(item.Name), 80)
		if name == "" {
			name = webhookURLHost(rawURL)
		}
		next = append(next, webhookTarget{ID: id, Name: name, URL: rawURL, Secret: secret, Enabled: enabled})
	}
	return s.storeWebhookTargetsDB(db, next)
}

func sendCustomWebhook(ctx context.Context, client *http.Client, target webhookTarget, m message) error {
	payload := map[string]any{
		"event":     m.Type,
		"type":      m.Type,
		"level":     m.Level,
		"title":     m.Title,
		"body":      m.Body,
		"source":    m.Source,
		"timestamp": m.At.Format(time.RFC3339),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.Secret != "" {
		ts := fmt.Sprintf("%d", m.At.Unix())
		req.Header.Set("X-ZJPanel-Secret", target.Secret)
		req.Header.Set("X-ZJPanel-Timestamp", ts)
		mac := hmac.New(sha256.New, []byte(target.Secret))
		_, _ = mac.Write([]byte(ts + "."))
		_, _ = mac.Write(body)
		req.Header.Set("X-ZJPanel-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func newWebhookTargetID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func maskWebhookURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/…"
}

func webhookURLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "Webhook"
	}
	return u.Host
}
