package i18n

import (
	"strings"
	"testing"
)

func TestParsePreference(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantMode    string
		wantLocale  Locale
		initialized bool
	}{
		{"empty", "", ModeManual, "", false},
		{"manual zh", `{"mode":"manual","locale":"zh-CN"}`, ModeManual, ZH, true},
		{"auto en", `{"mode":"auto","locale":"en-US"}`, ModeAuto, EN, true},
		{"mode default", `{"locale":"zh-TW"}`, ModeManual, ZH, true},
		{"unknown mode", `{"mode":"follow","locale":"en-GB"}`, ModeManual, EN, true},
		{"bad locale", `{"mode":"manual","locale":"fr-FR"}`, ModeManual, "", false},
		{"bad json", `not-json`, ModeManual, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, initialized := ParsePreference(c.raw)
			if initialized != c.initialized {
				t.Fatalf("initialized=%v, want %v", initialized, c.initialized)
			}
			if got.Mode != c.wantMode || got.Locale != c.wantLocale {
				t.Fatalf("got %+v, want mode=%s locale=%s", got, c.wantMode, c.wantLocale)
			}
		})
	}
}

func TestForcedOverridesLastSeen(t *testing.T) {
	defer ClearForced()
	defer SetLastSeen(Fallback)

	SetForced(ZH)
	SetLastSeen(EN)
	if got := LastSeen(); got != ZH {
		t.Fatalf("forced 应优先: got %s", got)
	}

	ClearForced()
	if got := LastSeen(); got != EN {
		t.Fatalf("清除 forced 后应回落到 lastSeen: got %s", got)
	}
}

func TestTOrFallback(t *testing.T) {
	if got := TOr(ZH, "not.exist", nil, "原文"); got != "原文" {
		t.Fatalf("缺 key 应回退 fallback: %s", got)
	}
	got := TOr(ZH, "notify.security.title", map[string]any{"kind": "测试类"}, "")
	if !strings.Contains(got, "测试类") {
		t.Fatalf("命中 key 应渲染占位符: %s", got)
	}
}