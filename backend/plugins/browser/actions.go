package browser

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"zjpanel/backend/internal/i18n"
)

//go:embed js/snapshot.js
var snapshotJS string

//go:embed js/resolve.js
var resolveJS string

var refPattern = regexp.MustCompile(`^e\d+$`)

// Do 执行一个 action，并记录到插件页操作时间线。
func (s *Service) Do(action string, args map[string]any) (any, error) {
	action = strings.TrimSpace(action)
	if action == "" {
		return nil, i18n.E("plugin.browser.error.action_required", nil)
	}
	s.touch()
	record := action != "status" && action != "tabs"
	var act *Activity
	start := time.Now()
	if record {
		act = s.beginActivity(action, str(args["tabId"]), summarize(action, args))
	}
	out, err := s.dispatch(action, args)
	if act != nil {
		s.finishActivity(act, start, out, err)
	}
	return out, err
}

func (s *Service) dispatch(action string, args map[string]any) (any, error) {
	switch action {
	case "status":
		return s.Status(), nil
	case "tabs":
		s.adoptTabs()
		return map[string]any{"tabs": s.Tabs(), "activeTabId": s.ActiveTabID()}, nil
	case "open":
		tab, err := s.OpenTab(str(args["url"]))
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "tabId": tab.ID, "tab": tab}, nil
	case "close":
		if err := s.CloseTab(str(args["tabId"])); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "stop":
		s.Stop()
		return map[string]any{"ok": true, "running": false}, nil
	case "navigate":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		rawURL := str(args["url"])
		if err := validateNavURL(rawURL, false); err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.navigateLocked(tab, rawURL)
	case "back", "forward", "reload":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.historyLocked(tab, action)
	case "snapshot":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.snapshotLocked(tab, numOf(args["maxChars"]), numOf(args["maxElements"]))
	case "click":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		t, err := parseTarget(args, true)
		if err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.clickLocked(tab, t)
	case "type":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		t, err := parseTarget(args, false)
		if err != nil {
			return nil, err
		}
		text := str(args["text"])
		clear := boolOf(args["clear"])
		submit := boolOf(args["submit"])
		if text == "" && !clear && !submit {
			return nil, i18n.E("plugin.browser.error.type_text_required", nil)
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.typeLocked(tab, t, text, clear, submit)
	case "press":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		key := strings.TrimSpace(str(args["key"]))
		if key == "" {
			return nil, i18n.E("plugin.browser.error.press_key_required", nil)
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.pressLocked(tab, key, stringsOf(args["modifiers"]))
	case "hover":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		t, err := parseTarget(args, true)
		if err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.hoverLocked(tab, t)
	case "scroll":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		t, err := parseTarget(args, false)
		if err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.scrollLocked(tab, t, numOf(args["deltaY"]))
	case "select":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		t, err := parseTarget(args, true)
		if err != nil {
			return nil, err
		}
		value := str(args["value"])
		if value == "" {
			return nil, i18n.E("plugin.browser.error.select_value_required", nil)
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.selectLocked(tab, t, value)
	case "wait":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.waitLocked(tab, strings.TrimSpace(str(args["selector"])), numOf(args["ms"]))
	case "eval":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		expr := str(args["expression"])
		if strings.TrimSpace(expr) == "" {
			return nil, i18n.E("plugin.browser.error.eval_expression_required", nil)
		}
		if len(expr) > maxEvalChars {
			return nil, i18n.E("plugin.browser.error.expression_too_long", map[string]any{"maxChars": maxEvalChars})
		}
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.evalLocked(tab, expr)
	case "logs":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		return map[string]any{"tabId": tab.ID, "logs": tab.diag.snapshot(numOf(args["limit"]))}, nil
	case "clear_logs":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		tab.diag.clear()
		return map[string]any{"ok": true, "tabId": tab.ID}, nil
	case "screenshot":
		tab, err := s.tab(str(args["tabId"]))
		if err != nil {
			return nil, err
		}
		full := boolOf(args["fullPage"])
		quality := numOf(args["quality"])
		tab.mu.Lock()
		defer tab.mu.Unlock()
		return s.screenshotLocked(tab, full, quality)
	default:
		return nil, i18n.E("plugin.browser.error.unknown_action", map[string]any{"action": action})
	}
}

func (s *Service) ActiveTabID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeID
}

// summarize 生成时间线上的一行操作说明。
func summarize(action string, args map[string]any) string {
	switch action {
	case "open", "navigate":
		return str(args["url"])
	case "click":
		if v := str(args["ref"]); v != "" {
			return "ref=" + v
		}
		if v := str(args["selector"]); v != "" {
			return "selector=" + v
		}
		return i18n.L("plugin.browser.activity.click_coord", map[string]any{"x": numOf(args["x"]), "y": numOf(args["y"])})
	case "type":
		n := utf8.RuneCountInString(str(args["text"]))
		key := "plugin.browser.activity.typed"
		if boolOf(args["submit"]) {
			key = "plugin.browser.activity.typed_submit"
		}
		return i18n.L(key, map[string]any{"n": n})
	case "press":
		return str(args["key"])
	case "select":
		return "value=" + str(args["value"])
	case "scroll":
		return fmt.Sprintf("deltaY=%d", numOf(args["deltaY"]))
	case "screenshot":
		if boolOf(args["fullPage"]) {
			return i18n.L("plugin.browser.activity.screenshot_full", nil)
		}
		return i18n.L("plugin.browser.activity.screenshot_viewport", nil)
	case "eval":
		return i18n.L("plugin.browser.activity.eval", nil)
	default:
		return ""
	}
}

// ---- 导航与页面快照 ----

func (s *Service) navigateTab(tab *Tab, rawURL string) error {
	tab.mu.Lock()
	defer tab.mu.Unlock()
	_, err := s.navigateLocked(tab, rawURL)
	return err
}

func (s *Service) navigateLocked(tab *Tab, rawURL string) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	if _, err := chromedp.Run(actx, chromedp.Navigate(rawURL)); err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.navigate_failed", nil)
	}
	s.waitReadyLocked(actx, 8*time.Second)
	s.refreshMetaLocked(actx, tab)
	return s.navResult(tab), nil
}

func (s *Service) historyLocked(tab *Tab, action string) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	var err error
	switch action {
	case "back":
		_, err = chromedp.Run(actx, chromedp.NavigateBack())
	case "forward":
		_, err = chromedp.Run(actx, chromedp.NavigateForward())
	default:
		_, err = chromedp.Run(actx, chromedp.Reload())
	}
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.history_failed", map[string]any{"action": action})
	}
	s.waitReadyLocked(actx, 8*time.Second)
	s.refreshMetaLocked(actx, tab)
	return s.navResult(tab), nil
}

type snapElement struct {
	Ref         string `json:"ref"`
	Tag         string `json:"tag"`
	Role        string `json:"role,omitempty"`
	Type        string `json:"type,omitempty"`
	Name        string `json:"name,omitempty"`
	Text        string `json:"text,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	Href        string `json:"href,omitempty"`
	Value       string `json:"value,omitempty"`
	Checked     bool   `json:"checked,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
	X           int    `json:"x"`
	Y           int    `json:"y"`
	W           int    `json:"w"`
	H           int    `json:"h"`
}

type snapResult struct {
	URL          string        `json:"url"`
	Title        string        `json:"title"`
	Text         string        `json:"text"`
	Elements     []snapElement `json:"elements"`
	ElementCount int           `json:"elementCount"`
	Viewport     struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"viewport"`
	Scroll struct {
		X              int `json:"x"`
		Y              int `json:"y"`
		Height         int `json:"height"`
		ViewportHeight int `json:"viewportHeight"`
	} `json:"scroll"`
}

type clearResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

type selectResult struct {
	OK    bool   `json:"ok"`
	Value string `json:"value"`
	Text  string `json:"text"`
	Error string `json:"error"`
}

func (s *Service) snapshotLocked(tab *Tab, maxChars, maxElements int) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	if maxChars <= 0 {
		maxChars = 8000
	}
	if maxChars > maxSnapshotChars {
		maxChars = maxSnapshotChars
	}
	if maxElements <= 0 {
		maxElements = 120
	}
	if maxElements > maxSnapshotElems {
		maxElements = maxSnapshotElems
	}
	opts, _ := json.Marshal(map[string]int{"maxChars": maxChars, "maxElements": maxElements})
	res, err := chromedp.Run(actx, chromedp.Evaluate[snapResult](snapshotJS+"("+string(opts)+")"))
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.snapshot_failed", nil)
	}
	tab.url, tab.title = res.URL, res.Title
	console, errs, networkCnt, failures := tab.diag.summary()
	return map[string]any{
		"tabId": tab.ID, "url": res.URL, "title": res.Title, "text": res.Text,
		"elements": res.Elements, "elementCount": res.ElementCount,
		"viewport": res.Viewport, "scroll": res.Scroll,
		"diagnostics": map[string]any{
			"console": console, "errors": errs, "network": networkCnt, "failures": failures,
		},
	}, nil
}

type resolveResult struct {
	Found    bool    `json:"found"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Tag      string  `json:"tag"`
	Text     string  `json:"text"`
	Editable bool    `json:"editable"`
	Error    string  `json:"error"`
}

func (s *Service) resolveLocked(actx context.Context, t targetSpec) (resolveResult, error) {
	payload, _ := json.Marshal(t.payload())
	res, err := chromedp.Run(actx, chromedp.Evaluate[resolveResult](resolveJS+"("+string(payload)+")"))
	if err != nil {
		return res, i18n.Wrap(err, "plugin.browser.error.resolve_failed", nil)
	}
	if !res.Found {
		if res.Error == "" {
			return res, i18n.E("plugin.browser.error.element_missing", nil)
		}
		return res, i18n.Wrap(errors.New(res.Error), "plugin.browser.error.element_missing", nil)
	}
	return res, nil
}

// ---- 交互动作 ----

func (s *Service) clickLocked(tab *Tab, t targetSpec) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	res, err := s.resolveLocked(actx, t)
	if err != nil {
		return nil, err
	}
	if err := chromedp.Do(actx,
		chromedp.MouseEvent(chromedp.MouseMoved, res.X, res.Y),
		chromedp.MouseClickXY(res.X, res.Y),
	); err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.click_failed", nil)
	}
	s.waitReadyLocked(actx, 4*time.Second)
	s.refreshMetaLocked(actx, tab)
	s.adoptTabs()
	return map[string]any{
		"ok": true, "tabId": tab.ID, "clicked": res.Text,
		"tag": res.Tag, "x": int(res.X), "y": int(res.Y),
		"url": tab.url, "title": tab.title,
	}, nil
}

func (s *Service) typeLocked(tab *Tab, t targetSpec, text string, clear, submit bool) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	res, err := s.resolveLocked(actx, t)
	if err != nil {
		return nil, err
	}
	if !res.Editable {
		return nil, i18n.E("plugin.browser.error.not_editable", map[string]any{"tag": res.Tag})
	}
	if err := chromedp.Do(actx,
		chromedp.MouseEvent(chromedp.MouseMoved, res.X, res.Y),
		chromedp.MouseClickXY(res.X, res.Y),
	); err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.focus_failed", nil)
	}
	payload, _ := json.Marshal(t.payload())
	clearJS := `(function(target, clear) {
  let el = null;
  if (target && target.ref) el = document.querySelector('[data-zjp-ref="' + target.ref + '"]');
  else if (target && target.selector) el = document.querySelector(target.selector);
  else el = document.activeElement;
  if (!el) return { ok: false, error: '没有可输入元素' };
  el.focus();
  if (clear) {
    const tag = el.tagName.toLowerCase();
    if (tag === 'input' || tag === 'textarea') el.value = '';
    else if (el.isContentEditable) el.textContent = '';
    else return { ok: false, error: '元素不支持清空' };
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  }
  return { ok: true, tag: el.tagName.toLowerCase() };
})(` + string(payload) + `, ` + fmt.Sprintf("%t", clear) + `)`
	var cr clearResult
	cr, err = chromedp.Run(actx, chromedp.Evaluate[clearResult](clearJS))
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.clear_input_failed", nil)
	}
	if !cr.OK {
		return nil, i18n.E("plugin.browser.error.clear_input_failed", map[string]any{"detail": cr.Error})
	}
	if text != "" {
		// Input.insertText 走 IME 通道，中文与 emoji 不会像逐键事件那样丢失。
		insert := chromedp.Func(func(ctx context.Context, tg *chromedp.Target) error {
			_, err := cdp.Call(ctx, tg, input.InsertText, input.InsertTextParams{Text: text})
			return err
		})
		if _, err := chromedp.Run(actx, insert); err != nil {
			return nil, i18n.Wrap(err, "plugin.browser.error.input_text_failed", nil)
		}
	}
	if submit {
		if _, err := chromedp.Run(actx, chromedp.KeyEvent(kb.Enter)); err != nil {
			return nil, i18n.Wrap(err, "plugin.browser.error.submit_failed", nil)
		}
		s.waitReadyLocked(actx, 6*time.Second)
	}
	sleepCtx(actx, 150*time.Millisecond)
	s.refreshMetaLocked(actx, tab)
	return map[string]any{
		"ok": true, "tabId": tab.ID, "chars": utf8.RuneCountInString(text),
		"cleared": clear, "submitted": submit, "url": tab.url, "title": tab.title,
	}, nil
}

func keySpec(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "enter", "return":
		return kb.Enter, nil
	case "tab":
		return kb.Tab, nil
	case "escape", "esc":
		return kb.Escape, nil
	case "backspace":
		return kb.Backspace, nil
	case "delete":
		return kb.Delete, nil
	case "arrowup", "up":
		return kb.ArrowUp, nil
	case "arrowdown", "down":
		return kb.ArrowDown, nil
	case "arrowleft", "left":
		return kb.ArrowLeft, nil
	case "arrowright", "right":
		return kb.ArrowRight, nil
	case "home":
		return kb.Home, nil
	case "end":
		return kb.End, nil
	case "pageup":
		return kb.PageUp, nil
	case "pagedown":
		return kb.PageDown, nil
	case "space":
		return " ", nil
	}
	if utf8.RuneCountInString(raw) == 1 {
		return raw, nil
	}
	return "", i18n.E("plugin.browser.error.unsupported_key", map[string]any{"key": raw})
}

func modifiersOf(list []string) []chromedp.Modifier {
	out := []chromedp.Modifier{}
	for _, item := range list {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "alt", "option":
			out = append(out, chromedp.ModifierAlt)
		case "ctrl", "control":
			out = append(out, chromedp.ModifierCtrl)
		case "meta", "cmd", "command", "win":
			out = append(out, chromedp.ModifierMeta)
		case "shift":
			out = append(out, chromedp.ModifierShift)
		}
	}
	return out
}

func (s *Service) pressLocked(tab *Tab, key string, modifiers []string) (map[string]any, error) {
	spec, err := keySpec(key)
	if err != nil {
		return nil, err
	}
	actx, cancel := s.actionContext(tab)
	defer cancel()
	opts := []chromedp.KeyOption{}
	if mods := modifiersOf(modifiers); len(mods) > 0 {
		opts = append(opts, chromedp.KeyModifiers(mods...))
	}
	if _, err := chromedp.Run(actx, chromedp.KeyEvent(spec, opts...)); err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.press_failed", nil)
	}
	if spec == kb.Enter {
		s.waitReadyLocked(actx, 6*time.Second)
	}
	sleepCtx(actx, 120*time.Millisecond)
	s.refreshMetaLocked(actx, tab)
	return map[string]any{"ok": true, "tabId": tab.ID, "key": key, "url": tab.url, "title": tab.title}, nil
}

func (s *Service) hoverLocked(tab *Tab, t targetSpec) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	res, err := s.resolveLocked(actx, t)
	if err != nil {
		return nil, err
	}
	if _, err := chromedp.Run(actx, chromedp.MouseEvent(chromedp.MouseMoved, res.X, res.Y)); err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.hover_failed", nil)
	}
	return map[string]any{"ok": true, "tabId": tab.ID, "hovered": res.Text, "tag": res.Tag}, nil
}

func (s *Service) scrollLocked(tab *Tab, t targetSpec, deltaY int) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	if deltaY == 0 {
		deltaY = 600
	}
	if deltaY > 20000 {
		deltaY = 20000
	}
	if deltaY < -20000 {
		deltaY = -20000
	}
	payload, _ := json.Marshal(t.payload())
	js := `(function(target, deltaY) {
  let el = null;
  if (target && target.ref) el = document.querySelector('[data-zjp-ref="' + target.ref + '"]');
  else if (target && target.selector) el = document.querySelector(target.selector);
  if (el) { el.scrollIntoView({ block: 'center', inline: 'center' }); return { ok: true, scrolledTo: String(el.innerText || el.value || '').slice(0, 140), y: window.scrollY }; }
  window.scrollBy(0, Number(deltaY) || 600);
  return { ok: true, y: window.scrollY, height: document.documentElement.scrollHeight, viewportHeight: window.innerHeight };
})(` + string(payload) + `, ` + fmt.Sprintf("%d", deltaY) + `)`
	out, err := chromedp.Run(actx, chromedp.Evaluate[map[string]any](js))
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.scroll_failed", nil)
	}
	sleepCtx(actx, 150*time.Millisecond)
	out["tabId"] = tab.ID
	return out, nil
}

func (s *Service) selectLocked(tab *Tab, t targetSpec, value string) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	payload, _ := json.Marshal(t.payload())
	js := `(function(target, value) {
  let el = null;
  if (target && target.ref) el = document.querySelector('[data-zjp-ref="' + target.ref + '"]');
  else if (target && target.selector) { try { el = document.querySelector(target.selector); } catch (e) { return { ok: false, error: e.message }; } }
  if (!el) return { ok: false, error: '元素不存在' };
  if (el.tagName.toLowerCase() !== 'select') return { ok: false, error: '目标不是 select' };
  const opt = Array.from(el.options).find(o => o.value === value || String(o.text).trim() === value);
  if (!opt) return { ok: false, error: '选项不存在: ' + value };
  el.value = opt.value;
  el.dispatchEvent(new Event('input', { bubbles: true }));
  el.dispatchEvent(new Event('change', { bubbles: true }));
  return { ok: true, value: el.value, text: String(opt.text).trim() };
})(` + string(payload) + `, ` + strconvQuote(value) + `)`
	out, err := chromedp.Run(actx, chromedp.Evaluate[selectResult](js))
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.select_failed", nil)
	}
	if !out.OK {
		return nil, i18n.E("plugin.browser.error.select_failed", map[string]any{"detail": out.Error})
	}
	return map[string]any{"ok": true, "tabId": tab.ID, "value": out.Value, "text": out.Text}, nil
}

func (s *Service) waitLocked(tab *Tab, selector string, ms int) (map[string]any, error) {
	if ms <= 0 {
		ms = 1000
	}
	if ms > 30000 {
		ms = 30000
	}
	actx, cancel := s.actionContext(tab)
	defer cancel()
	start := time.Now()
	if selector == "" {
		sleepCtx(actx, time.Duration(ms)*time.Millisecond)
		return map[string]any{"ok": true, "tabId": tab.ID, "waitedMs": time.Since(start).Milliseconds()}, nil
	}
	expr := `(function(sel) { try { return !!document.querySelector(sel) } catch (e) { return false } })(` + strconvQuote(selector) + `)`
	deadline := time.Now().Add(time.Duration(ms) * time.Millisecond)
	for {
		found, err := chromedp.Run(actx, chromedp.Evaluate[bool](expr))
		if err == nil && found {
			return map[string]any{"ok": true, "tabId": tab.ID, "found": true, "waitedMs": time.Since(start).Milliseconds()}, nil
		}
		if time.Now().After(deadline) {
			return map[string]any{"ok": true, "tabId": tab.ID, "found": false, "waitedMs": time.Since(start).Milliseconds()}, nil
		}
		sleepCtx(actx, 150*time.Millisecond)
		if actx.Err() != nil {
			return nil, i18n.E("plugin.browser.error.wait_cancelled", nil)
		}
	}
}

func (s *Service) evalLocked(tab *Tab, expr string) (map[string]any, error) {
	actx, cancel := s.actionContext(tab)
	defer cancel()
	out, err := chromedp.Run(actx, chromedp.Evaluate[any](expr, chromedp.EvalAwaitPromise))
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.eval_failed", nil)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		raw = []byte(fmt.Sprintf("%v", out))
	}
	truncated := len(raw) > maxEvalChars
	if truncated {
		return map[string]any{
			"ok": true, "tabId": tab.ID, "truncated": true,
			"result": string(raw[:maxEvalChars]) + "…",
		}, nil
	}
	return map[string]any{"ok": true, "tabId": tab.ID, "result": json.RawMessage(raw)}, nil
}

// ---- 截图 ----

func (s *Service) screenshotLocked(tab *Tab, full bool, quality int) (map[string]any, error) {
	if quality <= 0 {
		quality = 75
	}
	if quality < 20 {
		quality = 20
	}
	if quality > 95 {
		quality = 95
	}
	actx, cancel := s.actionContext(tab)
	defer cancel()
	data, err := s.captureLocked(actx, full, quality)
	if err != nil {
		return nil, err
	}
	file, err := s.saveShot(tab, data)
	if err != nil {
		return nil, err
	}
	if !full {
		tab.preview = data
		tab.previewAt = time.Now()
	}
	// 返回宿主机路径：模型/用户用 read_file 读的是宿主机文件系统，容器内的
	// /data/plugins-data/... 在宿主机上是 /opt/zjpanel/data/plugins-data/...。
	return map[string]any{
		"ok": true, "tabId": tab.ID, "path": s.ctx.HostPath(file), "bytes": len(data),
		"fullPage": full, "url": tab.url, "title": tab.title,
		"hint": i18n.L("plugin.browser.hint.screenshot", nil),
	}, nil
}

func (s *Service) captureLocked(actx context.Context, full bool, quality int) ([]byte, error) {
	q := int64(quality)
	params := page.CaptureScreenshotParams{
		Format:      page.CaptureScreenshotFormatJpeg,
		Quality:     &q,
		FromSurface: boolPtr(true),
	}
	if full {
		params.CaptureBeyondViewport = boolPtr(true)
		// 用页面布局尺寸裁一个安全上限，避免超长页面把 Chromium 的纹理上限打爆。
		metrics, err := chromedp.Run(actx, func(ctx context.Context, t *chromedp.Target) (page.GetLayoutMetricsResult, error) {
			return cdp.Call(ctx, t, page.GetLayoutMetrics, cdp.Empty{})
		})
		if err == nil && metrics.CSSContentSize != nil {
			w, h := metrics.CSSContentSize.Width, metrics.CSSContentSize.Height
			if w <= 0 {
				w = 1366
			}
			if h <= 0 {
				h = 900
			}
			if w > 1600 {
				h = h * 1600 / w
				w = 1600
			}
			if h > 8000 {
				h = 8000
			}
			params.Clip = &page.Viewport{X: 0, Y: 0, Width: w, Height: h, Scale: 1}
		}
	}
	data, err := chromedp.Run(actx, func(ctx context.Context, t *chromedp.Target) ([]byte, error) {
		res, err := cdp.Call(ctx, t, page.CaptureScreenshot, params)
		if err != nil {
			return nil, err
		}
		return res.Data, nil
	})
	if err != nil {
		return nil, i18n.Wrap(err, "plugin.browser.error.screenshot_failed", nil)
	}
	if len(data) == 0 {
		return nil, i18n.E("plugin.browser.error.screenshot_empty", nil)
	}
	return data, nil
}

func (s *Service) saveShot(tab *Tab, data []byte) (string, error) {
	dir := filepath.Join(s.ctx.DataDir(), "shots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", i18n.Wrap(err, "plugin.browser.error.screenshot_dir_failed", nil)
	}
	file := filepath.Join(dir, fmt.Sprintf("%s-%d.jpg", tab.ID, time.Now().UnixNano()))
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return "", i18n.Wrap(err, "plugin.browser.error.screenshot_write_failed", nil)
	}
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	pruneShots(dir, maxShotFiles)
	return file, nil
}

func pruneShots(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	type fileInfo struct {
		name string
		mod  time.Time
	}
	files := make([]fileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".jpg") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{name: e.Name(), mod: info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for i := 0; i < len(files)-keep; i++ {
		_ = os.Remove(filepath.Join(dir, files[i].name))
	}
}

// Preview 插件页画面轮询：1.5 秒内复用同一帧，避免两个页面各拍一次。
func (s *Service) Preview(tabID string) ([]byte, error) {
	tab, err := s.tab(tabID)
	if err != nil {
		return nil, err
	}
	tab.mu.Lock()
	defer tab.mu.Unlock()
	if len(tab.preview) > 0 && time.Since(tab.previewAt) < 1500*time.Millisecond {
		return tab.preview, nil
	}
	actx, cancel := context.WithTimeout(tab.ctx, 15*time.Second)
	defer cancel()
	data, err := s.captureLocked(actx, false, 60)
	if err != nil {
		return nil, err
	}
	tab.preview = data
	tab.previewAt = time.Now()
	return data, nil
}

// ---- 工具函数 ----

func (s *Service) actionContext(tab *Tab) (context.Context, context.CancelFunc) {
	return context.WithTimeout(tab.ctx, s.cfg.ActionTimeout)
}

func (s *Service) waitReadyLocked(actx context.Context, max time.Duration) {
	sleepCtx(actx, 250*time.Millisecond)
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		state, err := chromedp.Run(actx, chromedp.Evaluate[string](`document.readyState`))
		if err == nil && state == "complete" {
			return
		}
		sleepCtx(actx, 150*time.Millisecond)
		if actx.Err() != nil {
			return
		}
	}
}

func (s *Service) refreshMetaLocked(actx context.Context, tab *Tab) {
	meta, err := chromedp.Run(actx, chromedp.Evaluate[[]string](`[location.href, document.title]`))
	if err == nil && len(meta) >= 2 {
		tab.url, tab.title = meta[0], meta[1]
	}
}

func (s *Service) navResult(tab *Tab) map[string]any {
	return map[string]any{"ok": true, "tabId": tab.ID, "url": tab.url, "title": tab.title}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func boolPtr(b bool) *bool { return &b }

// strconvQuote 生成 JS 字符串字面量（JSON 转义等价于 JS 双引号字符串）。
func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
