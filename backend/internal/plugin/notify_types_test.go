package plugin

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/plugins/webhooks"
)

func TestManifestNotifyTypesValidation(t *testing.T) {
	base := `id: demo
name: Demo
version: 0.1.0
apiVersion: 1
permissions: [notify.send]
notifyTypes:
  - key: job_failed
    title: Job failed
    description: Notify on failure
    level: error
    default: true
`
	mf, err := parseManifestBytes([]byte(base))
	if err != nil {
		t.Fatalf("parse valid manifest: %v", err)
	}
	if err := mf.validate(); err != nil {
		t.Fatalf("valid notifyTypes rejected: %v", err)
	}
	if len(mf.NotifyTypes) != 1 || mf.NotifyTypes[0].Key != "job_failed" || !mf.NotifyTypes[0].Default {
		t.Fatalf("notifyTypes not decoded: %+v", mf.NotifyTypes)
	}

	cases := []struct{ name, yaml string }{
		{"missing permission", strings.Replace(base, "permissions: [notify.send]", "permissions: [ui]", 1)},
		{"invalid key", strings.Replace(base, "key: job_failed", "key: Job.Failed", 1)},
		{"invalid level", strings.Replace(base, "level: error", "level: fatal", 1)},
		{"empty title", strings.Replace(base, "title: Job failed", "title: ''", 1)},
		{"duplicate key", base + "  - key: job_failed\n    title: Again\n"},
	}
	for _, c := range cases {
		mf, err := parseManifestBytes([]byte(c.yaml))
		if err != nil {
			t.Fatalf("%s: parse: %v", c.name, err)
		}
		if err := mf.validate(); err == nil {
			t.Fatalf("%s: expected validation error", c.name)
		}
	}
}

func TestPluginNotifyTypePrefix(t *testing.T) {
	if got := pluginNotifyType("webhooks", "job_failed"); got != "webhooks.job_failed" {
		t.Fatalf("bare key should be prefixed, got %q", got)
	}
	if got := pluginNotifyType("webhooks", "webhooks.job_failed"); got != "webhooks.job_failed" {
		t.Fatalf("qualified key should stay unchanged, got %q", got)
	}
	if got := pluginNotifyType("cronjobs", "cron.failed"); got != "cron.failed" {
		t.Fatalf("core type should stay unchanged, got %q", got)
	}
}

func TestNotifyTypesLocalizationAndDecls(t *testing.T) {
	meta := localizeMeta(webhooks.New().Meta(), i18n.EN)
	found := false
	for _, ty := range meta.NotifyTypes {
		if ty.Key == "job_failed" {
			found = true
			if ty.Title == "" || ty.Title == "Webhook 执行失败" {
				t.Fatalf("webhooks notify type not localized: %+v", ty)
			}
		}
	}
	if !found {
		t.Fatal("webhooks meta missing job_failed notify type")
	}

	override, err := parseManifestBytes([]byte(`id: demo
name: Demo
version: 0.1.0
apiVersion: 1
permissions: [notify.send]
notifyTypes:
  - key: job_failed
    title: 默认标题
i18n:
  en-US:
    notifyTypes:
      job_failed:
        title: Custom title
        description: Custom desc
`))
	if err != nil {
		t.Fatal(err)
	}
	loc := localizeMeta(override.Meta, i18n.EN)
	if len(loc.NotifyTypes) != 1 || loc.NotifyTypes[0].Title != "Custom title" || loc.NotifyTypes[0].Description != "Custom desc" {
		t.Fatalf("manifest i18n override not applied: %+v", loc.NotifyTypes)
	}

	m, _ := newBadgeTestManager(t)
	m.RegisterBuiltin(webhooks.New)
	decls := m.NotifyTypeDecls(i18n.EN)
	var failed, ok bool
	for _, d := range decls {
		switch d.Key {
		case "webhooks.job_failed":
			failed = d.Default && d.Level == "error" && d.Source == "webhooks"
		case "webhooks.job_succeeded":
			ok = !d.Default && d.Level == "info"
		}
	}
	if !failed || !ok {
		t.Fatalf("manager notify declaration missing or wrong: %+v", decls)
	}
}
