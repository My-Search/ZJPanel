package browser

import (
	"testing"

	"github.com/chromedp/chromedp/kb"
)

func TestValidateNavURL(t *testing.T) {
	cases := []struct {
		url     string
		allow   bool
		wantErr bool
	}{
		{"https://example.com", false, false},
		{"http://127.0.0.1:9000/login", false, false},
		{"about:blank", false, false},
		{"", true, false},
		{"", false, true},
		{"file:///etc/passwd", false, true},
		{"javascript:alert(1)", false, true},
		{"ftp://example.com", false, true},
		{"https://", false, true},
	}
	for _, c := range cases {
		err := validateNavURL(c.url, c.allow)
		if (err != nil) != c.wantErr {
			t.Fatalf("validateNavURL(%q, %v) err=%v, wantErr=%v", c.url, c.allow, err, c.wantErr)
		}
	}
}

func TestParseTarget(t *testing.T) {
	if _, err := parseTarget(map[string]any{"ref": "e12"}, true); err != nil {
		t.Fatalf("ref 应合法: %v", err)
	}
	if _, err := parseTarget(map[string]any{"ref": "x12"}, true); err == nil {
		t.Fatal("非法 ref 应被拒绝")
	}
	if _, err := parseTarget(map[string]any{"ref": "e1", "selector": "#a"}, true); err == nil {
		t.Fatal("ref 与 selector 同时出现应被拒绝")
	}
	if _, err := parseTarget(map[string]any{"x": 10}, true); err == nil {
		t.Fatal("缺 y 应被拒绝")
	}
	target, err := parseTarget(map[string]any{"x": 10, "y": 20.5}, true)
	if err != nil || !target.HasXY || target.X != 10 || target.Y != 20.5 {
		t.Fatalf("坐标解析失败: %+v err=%v", target, err)
	}
	if _, err := parseTarget(map[string]any{}, true); err == nil {
		t.Fatal("require=true 且无目标应被拒绝")
	}
	if _, err := parseTarget(map[string]any{}, false); err != nil {
		t.Fatalf("require=false 应允许空目标（活动元素）: %v", err)
	}
}

func TestKeySpec(t *testing.T) {
	cases := map[string]string{
		"Enter":     kb.Enter,
		"return":    kb.Enter,
		"Tab":       kb.Tab,
		"Esc":       kb.Escape,
		"Backspace": kb.Backspace,
		"ArrowUp":   kb.ArrowUp,
		"PageDown":  kb.PageDown,
		"Space":     " ",
		"a":         "a",
	}
	for in, want := range cases {
		got, err := keySpec(in)
		if err != nil || got != want {
			t.Fatalf("keySpec(%q)=%q,err=%v want %q", in, got, err, want)
		}
	}
	if _, err := keySpec("NotAKey"); err == nil {
		t.Fatal("非法按键应被拒绝")
	}
}

func TestFindExecutableCustomMissing(t *testing.T) {
	if _, err := findExecutable(t.TempDir() + "/no-such-browser"); err == nil {
		t.Fatal("不存在的自定义可执行文件应被拒绝")
	}
}

func TestDiagSummary(t *testing.T) {
	d := newDiagLog()
	d.push(diagItem{Kind: "console", Level: "error"})
	d.push(diagItem{Kind: "console", Level: "log", OK: true})
	d.push(diagItem{Kind: "exception", Level: "error"})
	d.push(diagItem{Kind: "network", OK: false})
	d.push(diagItem{Kind: "network", OK: true})
	console, errs, network, failures := d.summary()
	if console != 2 || errs != 2 || network != 2 || failures != 1 {
		t.Fatalf("summary=%d,%d,%d,%d", console, errs, network, failures)
	}
	d.clear()
	if _, _, _, _ = d.summary(); len(d.items) != 0 {
		t.Fatal("clear 后不应保留日志")
	}
}
