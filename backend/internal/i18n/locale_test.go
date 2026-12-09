package i18n

import "testing"

func TestNegotiate(t *testing.T) {
	cases := []struct {
		explicit, accept string
		want             Locale
	}{
		{"", "zh-CN,zh;q=0.9,en;q=0.8", ZH},
		{"", "zh-TW", ZH},
		{"", "en-US,en;q=0.9", EN},
		{"", "fr-FR,en;q=0.5", EN},
		{"", "", EN},
		{"zh", "en-US", ZH},
		{"en", "zh-CN", EN},
		{"unknown", "zh-CN", ZH},
		{"", "en;q=0.2, zh;q=0.9", ZH},
	}
	for _, c := range cases {
		if got := Negotiate(c.explicit, c.accept); got != c.want {
			t.Fatalf("Negotiate(%q,%q)=%q want %q", c.explicit, c.accept, got, c.want)
		}
	}
}

func TestHasCJK(t *testing.T) {
	if !HasCJK("主机离线") || !HasCJK("エラー") || HasCJK("host offline") {
		t.Fatal("HasCJK mismatch")
	}
}

func TestRenderPlaceholders(t *testing.T) {
	got := render("Host {name} is {state}", map[string]any{"name": "web-1", "state": "up"})
	if got != "Host web-1 is up" {
		t.Fatalf("render = %q", got)
	}
}
