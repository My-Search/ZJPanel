package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

func TestWebhookTargetsSaveKeepClearAndValidate(t *testing.T) {
	s := newTestService(t)
	if err := s.SaveSettings(SettingsInput{WebhookTargets: []WebhookTargetInput{
		{Name: "  主接收端  ", URL: "https://hooks-a.example.com/secret/path", Secret: "sec-a"},
		{URL: "http://127.0.0.1:18080/hook"},
	}}); err != nil {
		t.Fatalf("save targets: %v", err)
	}
	targets, err := s.loadWebhookTargets()
	if err != nil || len(targets) != 2 {
		t.Fatalf("load targets: len=%d err=%v", len(targets), err)
	}
	if targets[0].ID == "" || targets[1].ID == "" || targets[0].ID == targets[1].ID {
		t.Fatalf("target ids not generated uniquely: %+v", targets)
	}
	if targets[1].Name != "127.0.0.1:18080" || !targets[1].Enabled {
		t.Fatalf("default name/enabled wrong: %+v", targets[1])
	}
	if strings.Contains(s.getSetting(keyWebhookTargets), "sec-a") || strings.Contains(s.getSetting(keyWebhookTargets), "/secret/path") {
		t.Fatal("webhook targets must be stored encrypted")
	}
	views := s.webhookTargetViews()
	if views[0].URLPreview != "https://hooks-a.example.com/…" || !views[0].HasSecret || strings.Contains(views[0].URLPreview, "secret/path") {
		t.Fatalf("views leaked url or missed flags: %+v", views[0])
	}

	off := false
	if err := s.SaveSettings(SettingsInput{WebhookTargets: []WebhookTargetInput{
		{ID: targets[0].ID, Enabled: &off},
	}}); err != nil {
		t.Fatalf("partial update: %v", err)
	}
	targets, _ = s.loadWebhookTargets()
	if len(targets) != 1 || targets[0].Enabled || targets[0].URL != "https://hooks-a.example.com/secret/path" || targets[0].Secret != "sec-a" {
		t.Fatalf("preserve/remove semantics wrong: %+v", targets)
	}
	if s.channelConfigured(ChannelWebhook) {
		t.Fatal("channel must not be configured when all targets disabled")
	}

	if err := s.SaveSettings(SettingsInput{WebhookTargets: []WebhookTargetInput{
		{ID: targets[0].ID, ClearSecret: true},
	}}); err != nil {
		t.Fatalf("clear secret: %v", err)
	}
	targets, _ = s.loadWebhookTargets()
	if targets[0].Secret != "" {
		t.Fatal("clearSecret did not clear secret")
	}

	if err := s.SaveSettings(SettingsInput{WeComWebhook: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=before"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(SettingsInput{
		WeComWebhook:   "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=after",
		WebhookTargets: []WebhookTargetInput{{ID: targets[0].ID}, {URL: "ftp://bad.example.com"}},
	}); err == nil {
		t.Fatal("invalid target url should fail SaveSettings")
	}
	after, _ := s.loadWebhookTargets()
	if len(after) != 1 || after[0].URL != targets[0].URL {
		t.Fatalf("failed validation mutated targets: %+v", after)
	}
	if got := s.openSecret(pkg.CtxNotifyWeComHook, keyWeComWebhook); !strings.HasSuffix(got, "key=before") {
		t.Fatalf("wecom webhook changed after rollback: %q", got)
	}

	tooMany := make([]WebhookTargetInput, maxWebhookTargets+1)
	for i := range tooMany {
		tooMany[i].URL = "https://example.com/hook"
	}
	if err := s.SaveSettings(SettingsInput{WebhookTargets: tooMany}); err == nil {
		t.Fatal("expected too_many error")
	}
}

type receivedHook struct {
	headers http.Header
	body    []byte
}

func TestWebhookChannelConcurrentFanoutAndPartialFailure(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	recv := make(chan receivedHook, 16)
	makeSrv := func(status int, tag string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			hits[tag]++
			mu.Unlock()
			recv <- receivedHook{headers: r.Header.Clone(), body: b}
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	ok1 := makeSrv(http.StatusOK, "ok1")
	ok2 := makeSrv(http.StatusOK, "ok2")
	bad := makeSrv(http.StatusInternalServerError, "bad")
	disabled := makeSrv(http.StatusOK, "disabled")

	s := newTestService(t)
	enabled := true
	off := false
	if err := s.SaveSettings(SettingsInput{WebhookTargets: []WebhookTargetInput{
		{Name: "ok1", URL: ok1.URL, Secret: "topsecret", Enabled: &enabled},
		{Name: "ok2", URL: ok2.URL, Enabled: &enabled},
		{Name: "disabled", URL: disabled.URL, Enabled: &off},
	}}); err != nil {
		t.Fatalf("save ok targets: %v", err)
	}

	s.SetTypeProvider(func(i18n.Locale) []TypeDef {
		return []TypeDef{{Key: "demo.hook", Source: "demo", Title: "Hook", Level: "error"}}
	})
	if err := s.SaveSettings(SettingsInput{Subs: map[string]map[string]bool{
		ChannelWebhook: {"demo.hook": true},
	}}); err != nil {
		t.Fatalf("save subs: %v", err)
	}
	s.Send("demo", Input{Type: "demo.hook", Level: "error", Title: "标题", Body: "正文"})

	seenSecrets := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case got := <-recv:
			var payload map[string]any
			if err := json.Unmarshal(got.body, &payload); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			if payload["event"] != "demo.hook" || payload["type"] != "demo.hook" || payload["title"] != "标题" || payload["body"] != "正文" || payload["source"] != "demo" {
				t.Fatalf("unexpected payload: %+v", payload)
			}
			if got.headers.Get("X-ZJPanel-Secret") == "topsecret" {
				ts := got.headers.Get("X-ZJPanel-Timestamp")
				mac := hmac.New(sha256.New, []byte("topsecret"))
				_, _ = mac.Write([]byte(ts + "."))
				_, _ = mac.Write(got.body)
				want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
				if got.headers.Get("X-ZJPanel-Signature") != want {
					t.Fatalf("signature mismatch: got %s want %s", got.headers.Get("X-ZJPanel-Signature"), want)
				}
				seenSecrets["signed"] = true
			} else {
				if got.headers.Get("X-ZJPanel-Signature") != "" {
					t.Fatal("signature sent without secret")
				}
				seenSecrets["unsigned"] = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for parallel webhook delivery")
		}
	}
	if !seenSecrets["signed"] || !seenSecrets["unsigned"] {
		t.Fatalf("did not receive from both enabled targets: %+v", seenSecrets)
	}
	mu.Lock()
	if hits["disabled"] != 0 || hits["ok1"] != 1 || hits["ok2"] != 1 {
		t.Fatalf("unexpected hit counts: %+v", hits)
	}
	mu.Unlock()

	if err := s.SaveSettings(SettingsInput{WebhookTargets: []WebhookTargetInput{
		{Name: "ok1", URL: ok1.URL, Enabled: &enabled},
		{Name: "bad-target", URL: bad.URL, Enabled: &enabled},
	}}); err != nil {
		t.Fatalf("save partial failure targets: %v", err)
	}
	err := s.channels[ChannelWebhook].Send(t.Context(), message{Type: "notify.test", Level: "info", Title: "t", Body: "b", Source: "core", At: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "bad-target") || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("partial failure error = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["ok1"] != 2 || hits["bad"] != 1 {
		t.Fatalf("healthy target must still receive on peer failure: %+v", hits)
	}
	if err := s.TestChannel(i18n.ZH, ChannelWebhook); err == nil {
		t.Fatal("TestChannel should report failure when one target fails")
	}
}

func TestMigrateLegacyWebhookPlugin(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			s := newTestService(t)
			if err := s.db.AutoMigrate(&model.PluginSetting{}, &model.PluginRecord{}, &model.PluginRevision{}, &model.PluginDiagnostic{}); err != nil {
				t.Fatal(err)
			}
			enc, err := s.box.SealECtx(pkg.CtxPluginSetting(legacyNotifyWebhookPluginID, "secret"), "legacy-secret")
			if err != nil {
				t.Fatal(err)
			}
			s.db.Create(&model.PluginRecord{PluginID: legacyNotifyWebhookPluginID, Name: "Webhook 通知", Enabled: enabled, Builtin: true})
			s.db.Create(&model.PluginRevision{PluginID: legacyNotifyWebhookPluginID, Version: "0.1.0"})
			s.db.Create(&model.PluginDiagnostic{PluginID: legacyNotifyWebhookPluginID, Kind: "test", Reason: "x"})
			s.db.Create(&model.PluginSetting{PluginID: legacyNotifyWebhookPluginID, Key: "hook_url", Value: "https://hooks.example.com/old", Kind: "text"})
			s.db.Create(&model.PluginSetting{PluginID: legacyNotifyWebhookPluginID, Key: "secret", Value: enc, Kind: "password", Encrypted: true})
			s.db.Create(&model.PluginSetting{PluginID: legacyNotifyWebhookPluginID, Key: "events", Value: "cert.failed,custom.topic", Kind: "text"})
			if err := s.SaveSettings(SettingsInput{Subs: map[string]map[string]bool{ChannelEmail: {"cert.failed": true}}}); err != nil {
				t.Fatal(err)
			}

			s.SetTypeProvider(func(i18n.Locale) []TypeDef { return nil })
			targets, err := s.loadWebhookTargets()
			if err != nil || len(targets) != 1 {
				t.Fatalf("migrated targets: %+v err=%v", targets, err)
			}
			if targets[0].URL != "https://hooks.example.com/old" || targets[0].Secret != "legacy-secret" || targets[0].Enabled != enabled {
				t.Fatalf("migrated target fields wrong: %+v", targets[0])
			}
			subs := s.loadSubs()
			if subs[ChannelWebhook]["cert.failed"] != true || subs[ChannelWebhook]["custom.topic"] != true || subs[ChannelWebhook]["cert.issued"] != false {
				t.Fatalf("migrated webhook subs wrong: %+v", subs[ChannelWebhook])
			}
			if subs[ChannelEmail]["cert.failed"] != true {
				t.Fatalf("existing email subs clobbered: %+v", subs)
			}
			for _, m := range []any{&model.PluginSetting{}, &model.PluginRecord{}, &model.PluginRevision{}, &model.PluginDiagnostic{}} {
				var cnt int64
				s.db.Model(m).Where("plugin_id = ?", legacyNotifyWebhookPluginID).Count(&cnt)
				if cnt != 0 {
					t.Fatalf("legacy rows not cleaned for %T: %d", m, cnt)
				}
			}

			s.SetTypeProvider(func(i18n.Locale) []TypeDef { return nil })
			again, _ := s.loadWebhookTargets()
			if len(again) != 1 || again[0].ID != targets[0].ID {
				t.Fatalf("migration not idempotent: %+v vs %+v", again, targets)
			}
		})
	}
}
