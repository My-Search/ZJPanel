package notify

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Setting{}, &model.Notification{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s := New(db, pkg.NewSecretBox(key), ws.NewHub(), bus.New())
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return s
}

func TestTypeDefsMergeBuiltinPluginAndLegacy(t *testing.T) {
	s := newTestService(t)
	s.SetTypeProvider(func(i18n.Locale) []TypeDef {
		return []TypeDef{{Key: "demo.job_failed", Source: "demo", SourceName: "Demo", Title: "Demo failed", Level: "error", Default: true}}
	})
	_ = s.db.Create(&model.Notification{Type: "legacy.old", Source: "legacy"})
	defs := s.TypeDefs(i18n.ZH)
	got := map[string]TypeDef{}
	for _, d := range defs {
		got[d.Key] = d
	}
	for _, key := range []string{"cert.failed", "demo.job_failed", "legacy.old"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing type %s in %v", key, keys(defs))
		}
	}
	if got["demo.job_failed"].Default != true || got["demo.job_failed"].Level != "error" {
		t.Fatalf("plugin declaration not normalized: %+v", got["demo.job_failed"])
	}
	if !got["legacy.old"].Legacy || got["legacy.old"].Default {
		t.Fatalf("legacy type should be off by default: %+v", got["legacy.old"])
	}
}

func keys(defs []TypeDef) []string {
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.Key)
	}
	return out
}

func TestSubscriptionsNormalizeAgainstDeclaredDefaults(t *testing.T) {
	s := newTestService(t)
	s.SetTypeProvider(func(i18n.Locale) []TypeDef {
		return []TypeDef{
			{Key: "demo.on", Source: "demo", Title: "On", Level: "info", Default: true},
			{Key: "demo.off", Source: "demo", Title: "Off", Level: "info"},
		}
	})
	if err := s.SaveSettings(SettingsInput{Subs: map[string]map[string]bool{
		"wecom": {"demo.on": true, "demo.off": true, "unknown": false},
		"bad":   {"demo.on": true},
		"email": {"demo.on": false},
	}}); err != nil {
		t.Fatalf("save: %v", err)
	}
	subs := s.loadSubs()
	if _, ok := subs["wecom"]["demo.on"]; ok {
		t.Fatal("等于声明默认值的显式订阅不应落库")
	}
	if subs["wecom"]["demo.off"] != true {
		t.Fatal("显式开启默认关闭的类型应保留")
	}
	if subs["email"]["demo.on"] != false {
		t.Fatal("显式关闭默认开启的类型应保留")
	}
	if _, ok := subs["bad"]; ok {
		t.Fatal("未知渠道不应保存")
	}
	if _, ok := subs["wecom"]["unknown"]; ok {
		t.Fatal("未知类型不应保存")
	}
	if !resolveSub(subs, "wecom", "demo.on", true) {
		t.Fatal("未保存覆盖时应使用声明默认值")
	}
	if resolveSub(subs, "email", "demo.on", true) {
		t.Fatal("显式关闭应优先于声明默认值")
	}
}

func TestLegacySubsMigrationToV2(t *testing.T) {
	s := newTestService(t)
	if err := s.setSetting(keySubs, `{"cert.failed":true,"sitecheck.down":false}`); err != nil {
		t.Fatalf("set legacy subs: %v", err)
	}
	subs := s.loadSubs()
	if subs[ChannelEmail]["cert.failed"] != true {
		t.Fatalf("legacy email subs not migrated: %+v", subs)
	}
	if err := s.SaveSettings(SettingsInput{Subs: subs}); err != nil {
		t.Fatalf("save migrated: %v", err)
	}
	raw := s.getSetting(keySubs)
	var nested map[string]map[string]bool
	if err := json.Unmarshal([]byte(raw), &nested); err != nil {
		t.Fatalf("saved subs not valid nested JSON: %q (%v)", raw, err)
	}
	if nested["email"]["cert.failed"] != true || nested["email"]["sitecheck.down"] != false {
		t.Fatalf("migrated email overrides lost: %+v", nested)
	}
}

func TestSendDeliversWeComByDeclaredDefault(t *testing.T) {
	s := newTestService(t)
	reqCh := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqCh <- b
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer srv.Close()

	s.SetTypeProvider(func(i18n.Locale) []TypeDef {
		return []TypeDef{{Key: "demo.job_failed", Source: "demo", Title: "失败", Level: "error", Default: true}}
	})
	if err := s.SaveSettings(SettingsInput{WeComWebhook: srv.URL}); err != nil {
		t.Fatalf("save wecom: %v", err)
	}
	s.Send("demo", Input{Type: "demo.job_failed", Level: "error", Title: "boom", Body: "detail"})

	select {
	case raw := <-reqCh:
		var payload struct {
			MsgType  string `json:"msgtype"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode wecom payload: %v", err)
		}
		if payload.MsgType != "markdown" || !strings.Contains(payload.Markdown.Content, "boom") || !strings.Contains(payload.Markdown.Content, "detail") {
			t.Fatalf("wecom payload = %q", string(raw))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wecom channel did not deliver within 3s")
	}
	var cnt int64
	if err := s.db.Model(&model.Notification{}).Count(&cnt).Error; err != nil || cnt != 1 {
		t.Fatalf("in-app notification not recorded: count=%d err=%v", cnt, err)
	}
}

func TestChannelPayloadsAndSignatures(t *testing.T) {
	client := &http.Client{Timeout: 2 * time.Second}
	msg := message{Type: "demo.job_failed", Level: "error", Title: "标题", Body: "正文", Source: "demo", At: time.Now()}

	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer srv.Close()
	if err := sendWeCom(t.Context(), client, srv.URL, msg); err != nil {
		t.Fatalf("sendWeCom: %v", err)
	}
	if got["msgtype"] != "markdown" || !strings.Contains(got["markdown"].(map[string]any)["content"].(string), "标题") {
		t.Fatalf("wecom payload = %+v", got)
	}

	now := time.UnixMilli(1700000000000)
	ts := "1700000000000"
	secret := "sec"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "\n" + secret))
	wantSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	var ding map[string]any
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("timestamp") != ts || q.Get("sign") != wantSign {
			t.Errorf("dingtalk signature mismatch: %v", r.URL.RawQuery)
		}
		_ = json.NewDecoder(r.Body).Decode(&ding)
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer srv.Close()
	if err := sendDingTalk(t.Context(), client, srv.URL, secret, msg, now); err != nil {
		t.Fatalf("sendDingTalk: %v", err)
	}
	md := ding["markdown"].(map[string]any)
	if ding["msgtype"] != "markdown" || md["title"] != "标题" || !strings.Contains(md["text"].(string), "正文") {
		t.Fatalf("dingtalk payload = %+v", ding)
	}

	nowF := time.Unix(1700000000, 0)
	tsF := "1700000000"
	macF := hmac.New(sha256.New, []byte(tsF+"\n"+secret))
	wantFeiSign := base64.StdEncoding.EncodeToString(macF.Sum(nil))
	var fei map[string]any
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&fei)
		if fei["timestamp"] != tsF || fei["sign"] != wantFeiSign {
			t.Errorf("feishu signature mismatch: %+v", fei)
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"success"}`)
	}))
	defer srv.Close()
	if err := sendFeishu(t.Context(), client, srv.URL, secret, msg, nowF); err != nil {
		t.Fatalf("sendFeishu: %v", err)
	}
	card := fei["card"].(map[string]any)
	header := card["header"].(map[string]any)
	if fei["msg_type"] != "interactive" || header["template"] != "red" {
		t.Fatalf("feishu card = %+v", card)
	}
}

func TestChannelErrorResponses(t *testing.T) {
	client := &http.Client{Timeout: 2 * time.Second}
	msg := message{Type: "x", Level: "info", Title: "t", Body: "b", Source: "s", At: time.Now()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"errcode":11002,"errmsg":"invalid key"}`)
	}))
	defer srv.Close()
	if err := sendWeCom(t.Context(), client, srv.URL, msg); err == nil || !strings.Contains(err.Error(), "11002") {
		t.Fatalf("wecom error = %v", err)
	}
	if err := sendDingTalk(t.Context(), client, srv.URL, "", msg, time.Now()); err == nil || !strings.Contains(err.Error(), "11002") {
		t.Fatalf("dingtalk error = %v", err)
	}
	srv.Close()
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":9499,"msg":"bad request"}`)
	}))
	defer srv.Close()
	if err := sendFeishu(t.Context(), client, srv.URL, "", msg, time.Now()); err == nil || !strings.Contains(err.Error(), "9499") {
		t.Fatalf("feishu error = %v", err)
	}
}

func TestSaveSettingsValidatesAndClears(t *testing.T) {
	s := newTestService(t)
	if err := s.SaveSettings(SettingsInput{WeComWebhook: "not-a-url"}); err == nil {
		t.Fatal("invalid webhook url should fail")
	}
	if err := s.SaveSettings(SettingsInput{WeComWebhook: "https://example.com/hook"}); err != nil {
		t.Fatalf("save valid webhook: %v", err)
	}
	if s.getSetting(keyWeComWebhook) == "" {
		t.Fatal("webhook not stored")
	}
	if err := s.SaveSettings(SettingsInput{ClearWeComWebhook: true}); err != nil {
		t.Fatalf("clear webhook: %v", err)
	}
	if s.getSetting(keyWeComWebhook) != "" {
		t.Fatal("webhook not cleared")
	}
	s.SaveSettings(SettingsInput{WeComWebhook: "https://example.com/hook"})
	s.SaveSettings(SettingsInput{Rcpt: "a@b.c"})
	if s.getSetting(keyWeComWebhook) == "" {
		t.Fatal("webhook should be preserved when field left empty")
	}
}
