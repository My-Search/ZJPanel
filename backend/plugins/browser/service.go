package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"

	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

// 默认参数与硬上限：宁可拒绝一次超限请求，也不让面板被模型拖进长页面渲染。
const (
	defaultIdleSec      = 600
	defaultActionSec    = 30
	defaultMaxTabs      = 20
	maxSnapshotChars    = 40000
	maxSnapshotElems    = 300
	maxEvalChars        = 64 << 10
	maxLogItems         = 300
	maxActivityItems    = 120
	maxShotFiles        = 80
	browserStartTimeout = 40 * time.Second
)

// config 插件设置解析后的运行参数。
type config struct {
	Executable    string
	IdleTimeout   time.Duration
	ActionTimeout time.Duration
	MaxTabs       int
	ExtraArgs     []string
}

// Service 浏览器进程 + 标签页管理器。插件启用期间常驻，浏览器进程懒启动。
type Service struct {
	ctx sdk.Context
	cfg config

	mu            sync.Mutex
	browserCtx    context.Context
	browserCancel context.CancelFunc
	allocCancel   context.CancelFunc
	running       bool
	startedAt     *time.Time
	lastUsed      time.Time
	lastErr       string
	executable    string
	profileDir    string
	rootTargetID  string // 浏览器启动时自带的空白目标，不暴露给 Agent

	tabs     map[string]*Tab
	order    []string
	activeID string
	seq      int64

	activity []*Activity
	actSeq   int64
}

// Tab 一个受管标签页。ctx 是 chromedp 的子上下文，cancel 会关闭该标签页。
type Tab struct {
	ID        string
	TargetID  string
	ctx       context.Context
	cancel    context.CancelFunc
	createdAt time.Time
	lastUsed  time.Time

	mu        sync.Mutex // 同一标签页上的动作串行执行（chromedp 上下文不并发安全）
	url       string
	title     string
	diag      *diagLog
	preview   []byte
	previewAt time.Time
}

// TabView 对外的标签页视图。
type TabView struct {
	ID         string    `json:"id"`
	URL        string    `json:"url"`
	Title      string    `json:"title"`
	CreatedAt  time.Time `json:"createdAt"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	Console    int       `json:"console"`
	Errors     int       `json:"errors"`
	Network    int       `json:"network"`
	Failures   int       `json:"failures"`
}

// Activity 一次浏览器动作（插件页时间线）。
type Activity struct {
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	Action     string    `json:"action"`
	TabID      string    `json:"tabId,omitempty"`
	URL        string    `json:"url,omitempty"`
	Title      string    `json:"title,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	Status     string    `json:"status"` // running | ok | error
	DurationMs int64     `json:"durationMs"`
	Error      string    `json:"error,omitempty"`
}

// StatusView 插件页/ MCP status 的完整快照。
type StatusView struct {
	Available      bool       `json:"available"`
	Executable     string     `json:"executable,omitempty"`
	Running        bool       `json:"running"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	LastUsedAt     *time.Time `json:"lastUsedAt,omitempty"`
	IdleTimeoutSec int        `json:"idleTimeoutSec"`
	MaxTabs        int        `json:"maxTabs"`
	ProfileDir     string     `json:"profileDir,omitempty"`
	LastError      string     `json:"lastError,omitempty"`
	Tabs           []TabView  `json:"tabs"`
	ActiveTabID    string     `json:"activeTabId,omitempty"`
	Activity       []Activity `json:"activity"`
}

// NewService 构造服务（不启动浏览器）。
func NewService(ctx sdk.Context) *Service {
	return &Service{
		ctx:      ctx,
		tabs:     map[string]*Tab{},
		cfg:      config{IdleTimeout: defaultIdleSec * time.Second, ActionTimeout: defaultActionSec * time.Second, MaxTabs: defaultMaxTabs},
		activity: []*Activity{},
	}
}

// Configure 读取声明式设置；非法数值回退默认值，不让一个坏设置拖垮插件启用。
func (s *Service) Configure() {
	get := func(k string) string {
		v, err := s.ctx.SettingGet(k)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(v)
	}
	cfg := config{
		Executable:    get("executable"),
		IdleTimeout:   defaultIdleSec * time.Second,
		ActionTimeout: defaultActionSec * time.Second,
		MaxTabs:       defaultMaxTabs,
	}
	if n := atoiDefault(get("idle_timeout_sec"), defaultIdleSec); n >= 0 {
		cfg.IdleTimeout = time.Duration(n) * time.Second
	}
	if n := atoiDefault(get("action_timeout_sec"), defaultActionSec); n >= 5 {
		cfg.ActionTimeout = time.Duration(n) * time.Second
	}
	if n := atoiDefault(get("max_tabs"), defaultMaxTabs); n >= 1 {
		cfg.MaxTabs = n
	}
	for _, line := range strings.Split(get("extra_args"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cfg.ExtraArgs = append(cfg.ExtraArgs, strings.Fields(line)...)
	}
	s.mu.Lock()
	s.cfg = cfg
	if cfg.Executable != "" {
		s.executable = cfg.Executable
	}
	s.mu.Unlock()
}

// ---- 进程生命周期 ----

// EnsureStarted 懒启动浏览器（首次 MCP 动作/插件页操作时调用）。
func (s *Service) EnsureStarted() error {
	s.mu.Lock()
	err := s.ensureStartedLocked()
	s.mu.Unlock()
	s.syncMenuBadge()
	return err
}

func (s *Service) ensureStartedLocked() error {
	if s.running && s.browserCtx != nil {
		s.lastUsed = time.Now()
		return nil
	}
	path, err := findExecutable(s.cfg.Executable)
	if err != nil {
		s.lastErr = i18n.LocalizeDetail(i18n.LastSeen(), err)
		return err
	}
	profile := filepath.Join(s.ctx.DataDir(), "profile")
	if err := os.MkdirAll(profile, 0o755); err != nil {
		return i18n.Wrap(err, "plugin.browser.error.create_profile_dir", nil)
	}

	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.ExecPath(path),
		chromedp.NoSandbox,
		chromedp.Flag("disable-setuid-sandbox", true),
		chromedp.UserDataDir(profile),
		chromedp.WindowSize(1366, 900),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("mute-audio", true),
		chromedp.Flag("lang", "zh-CN"),
		chromedp.Flag("disable-notifications", true),
		chromedp.Flag("deny-permission-prompts", true),
	)
	for _, arg := range s.cfg.ExtraArgs {
		if !strings.HasPrefix(arg, "--") {
			continue
		}
		raw := strings.TrimPrefix(arg, "--")
		if raw == "" {
			continue
		}
		if k, v, ok := strings.Cut(raw, "="); ok {
			opts = append(opts, chromedp.Flag(k, v))
		} else {
			opts = append(opts, chromedp.Flag(raw, true))
		}
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)

	// 首次 Run 才真正拉起进程；它绑定 browserCtx 的生命周期，所以不能用带超时的 ctx。
	done := make(chan error, 1)
	go func() {
		_, err := chromedp.Run(browserCtx, chromedp.Title())
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			browserCancel()
			allocCancel()
			s.lastErr = i18n.L("plugin.browser.error.launch_failed", nil) + ": " + err.Error()
			return i18n.Wrap(err, "plugin.browser.error.launch_failed", nil)
		}
	case <-time.After(browserStartTimeout):
		browserCancel()
		allocCancel()
		s.lastErr = i18n.L("plugin.browser.error.launch_timeout", nil)
		return i18n.E("plugin.browser.error.launch_timeout", nil)
	}

	now := time.Now()
	rootID := ""
	if c := chromedp.FromContext(browserCtx); c != nil && c.Target != nil {
		rootID = string(c.Target.TargetID)
	}
	s.browserCtx = browserCtx
	s.browserCancel = browserCancel
	s.allocCancel = allocCancel
	s.rootTargetID = rootID
	s.running = true
	s.startedAt = &now
	s.lastUsed = now
	s.lastErr = ""
	s.executable = path
	s.profileDir = profile
	s.tabs = map[string]*Tab{}
	s.order = nil
	s.activeID = ""
	slog.Info("Agent浏览器已启动", "executable", path)
	return nil
}

// Stop 关闭浏览器与全部标签页（插件页「停止」/MCP stop/空闲回收使用）。
func (s *Service) Stop() {
	s.stop("")
}

func (s *Service) stop(reason string) {
	s.mu.Lock()
	tabs := make([]*Tab, 0, len(s.tabs))
	for _, t := range s.tabs {
		tabs = append(tabs, t)
	}
	browserCancel := s.browserCancel
	allocCancel := s.allocCancel
	running := s.running
	s.running = false
	s.browserCtx = nil
	s.browserCancel = nil
	s.allocCancel = nil
	s.rootTargetID = ""
	s.startedAt = nil
	s.tabs = map[string]*Tab{}
	s.order = nil
	s.activeID = ""
	if reason != "" {
		s.lastErr = reason
	}
	s.mu.Unlock()
	s.syncMenuBadge()
	if !running {
		return
	}
	for _, t := range tabs {
		t.cancel()
	}
	if browserCancel != nil {
		browserCancel()
	}
	if allocCancel != nil {
		allocCancel()
	}
	slog.Info("Agent浏览器已停止", "reason", reason)
}

// Shutdown 插件停用/面板退出时调用。
func (s *Service) Shutdown() {
	s.stop("")
}

// Reap 每分钟执行：进程探活 + 空闲回收。
func (s *Service) Reap() {
	s.mu.Lock()
	running := s.running
	bctx := s.browserCtx
	lastUsed := s.lastUsed
	idle := s.cfg.IdleTimeout
	s.mu.Unlock()
	if !running || bctx == nil {
		return
	}

	// browserCtx 是 chromedp 上下文；Targets 是浏览器级调用，不会新建标签页。
	// 渲染线程忙不等于浏览器主进程死，探活失败重试一次再判死，避免误杀。
	probe := func(timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(bctx, timeout)
		defer cancel()
		_, err := chromedp.Targets(ctx)
		return err
	}
	if err := probe(8 * time.Second); err != nil && probe(8*time.Second) != nil {
		s.stop(i18n.L("plugin.browser.status.process_exited", map[string]any{"detail": err.Error()}))
		return
	}
	if idle > 0 && time.Since(lastUsed) > idle {
		s.stop(i18n.L("plugin.browser.status.idle_timeout", nil))
	}
}

func (s *Service) touch() {
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

// syncMenuBadge 把「已打开标签页数」同步到侧栏菜单角标：
// 浏览器启动且确实有标签页时才显示数字，停止/没有标签页时清除。
func (s *Service) syncMenuBadge() {
	s.mu.Lock()
	n := 0
	if s.running {
		n = len(s.tabs)
	}
	s.mu.Unlock()
	s.ctx.SetMenuBadge(n)
}

// ---- 标签页 ----

// OpenTab 新建标签页；url 为空时停在 about:blank。返回标签页视图。
func (s *Service) OpenTab(rawURL string) (TabView, error) {
	if err := validateNavURL(rawURL, true); err != nil {
		return TabView{}, err
	}
	if err := s.EnsureStarted(); err != nil {
		return TabView{}, err
	}
	s.mu.Lock()
	if len(s.tabs) >= s.cfg.MaxTabs {
		maxTabs := s.cfg.MaxTabs
		s.mu.Unlock()
		return TabView{}, i18n.E("plugin.browser.error.too_many_tabs", map[string]any{"maxTabs": maxTabs})
	}
	bctx := s.browserCtx
	s.seq++
	id := tabID(s.seq)
	tabCtx, tabCancel := chromedp.NewContext(bctx)
	// 第一次 Run 会在共享浏览器里新建一个目标；用 Title 作为空动作让它完成 attach。
	// 注意：target 的读循环绑定在 Run 的 ctx 上，所以这里不能套带超时/可取消的派生 ctx。
	if _, err := chromedp.Run(tabCtx, chromedp.Title()); err != nil {
		tabCancel()
		s.mu.Unlock()
		return TabView{}, i18n.Wrap(err, "plugin.browser.error.new_tab_failed", nil)
	}
	info := chromedp.FromContext(tabCtx)
	targetID := ""
	if info != nil && info.Target != nil {
		targetID = string(info.Target.TargetID)
	}
	tab := &Tab{
		ID: id, TargetID: targetID, ctx: tabCtx, cancel: tabCancel,
		createdAt: time.Now(), lastUsed: time.Now(), diag: newDiagLog(),
	}
	s.tabs[id] = tab
	s.order = append(s.order, id)
	s.activeID = id
	s.mu.Unlock()
	s.syncMenuBadge()
	// 目标建立后再订阅事件，避免与 attach 竞争；回调只写内存环，必须快速返回。
	_ = chromedp.Listen(tabCtx, tab.diag.onEvent)
	s.touch()

	if strings.TrimSpace(rawURL) != "" && !isBlankURL(rawURL) {
		if err := s.navigateTab(tab, rawURL); err != nil {
			return tab.view(), err
		}
	}
	return tab.view(), nil
}

// CloseTab 关闭标签页（root 目标不在列表中，关闭全部标签页不会杀浏览器）。
func (s *Service) CloseTab(tabID string) error {
	tab, err := s.tab(tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	s.mu.Lock()
	delete(s.tabs, tab.ID)
	for i, id := range s.order {
		if id == tab.ID {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	if s.activeID == tab.ID {
		s.activeID = ""
		if len(s.order) > 0 {
			s.activeID = s.order[len(s.order)-1]
		}
	}
	s.mu.Unlock()
	tab.mu.Unlock()
	tab.cancel()
	s.touch()
	s.syncMenuBadge()
	return nil
}

// tab 解析标签页引用；空值取当前活动标签页，仍为空则报错。
func (s *Service) tab(id string) (*Tab, error) {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		id = s.activeID
	}
	if id == "" && len(s.order) > 0 {
		id = s.order[0]
	}
	t := s.tabs[id]
	if t == nil {
		return nil, i18n.E("plugin.browser.error.tab_not_found", nil)
	}
	s.activeID = id
	return t, nil
}

func (t *Tab) view() TabView {
	t.mu.Lock()
	url, title := t.url, t.title
	t.mu.Unlock()
	console, errs, network, failures := t.diag.summary()
	return TabView{
		ID: t.ID, URL: clipText(url, 1000), Title: clipText(title, 512),
		CreatedAt: t.createdAt, LastUsedAt: t.lastUsed,
		Console: console, Errors: errs, Network: network, Failures: failures,
	}
}

// Tabs 列出全部标签页。
func (s *Service) Tabs() []TabView {
	s.mu.Lock()
	ids := append([]string{}, s.order...)
	tabs := make(map[string]*Tab, len(s.tabs))
	for k, v := range s.tabs {
		tabs[k] = v
	}
	s.mu.Unlock()
	out := make([]TabView, 0, len(ids))
	for _, id := range ids {
		if t := tabs[id]; t != nil {
			out = append(out, t.view())
		}
	}
	return out
}

// ---- 状态 / 活动 ----

// Status 返回当前状态（不会主动重启浏览器）。
func (s *Service) Status() StatusView {
	path, _ := findExecutable(s.cfg.Executable)
	s.mu.Lock()
	running := s.running
	startedAt := s.startedAt
	lastUsed := s.lastUsed
	active := s.activeID
	idleSec := int(s.cfg.IdleTimeout / time.Second)
	maxTabs := s.cfg.MaxTabs
	profile := s.profileDir
	lastErr := s.lastErr
	executable := s.executable
	if executable == "" {
		executable = path
	}
	acts := make([]Activity, 0, len(s.activity))
	for _, a := range s.activity {
		acts = append(acts, *a)
	}
	s.mu.Unlock()
	var lastPtr *time.Time
	if running && !lastUsed.IsZero() {
		t := lastUsed
		lastPtr = &t
	}
	return StatusView{
		Available:      path != "",
		Executable:     executable,
		Running:        running,
		StartedAt:      startedAt,
		LastUsedAt:     lastPtr,
		IdleTimeoutSec: idleSec,
		MaxTabs:        maxTabs,
		ProfileDir:     profile,
		LastError:      lastErr,
		Tabs:           s.Tabs(),
		ActiveTabID:    active,
		Activity:       acts,
	}
}

func (s *Service) beginActivity(action, tabID, summary string) *Activity {
	url, title := "", ""
	if tabID != "" {
		s.mu.Lock()
		t := s.tabs[tabID]
		s.mu.Unlock()
		if t != nil {
			t.mu.Lock()
			url, title = t.url, t.title
			t.mu.Unlock()
		}
	}
	act := &Activity{
		At: time.Now(), Action: action, Status: "running", Summary: clipText(summary, 300),
		TabID: tabID, URL: clipText(url, 1000), Title: clipText(title, 512),
	}
	s.mu.Lock()
	s.actSeq++
	act.ID = fmt.Sprintf("a%d", s.actSeq)
	s.activity = append(s.activity, act)
	if len(s.activity) > maxActivityItems {
		s.activity = append([]*Activity{}, s.activity[len(s.activity)-maxActivityItems:]...)
	}
	s.mu.Unlock()
	return act
}

func (s *Service) finishActivity(act *Activity, start time.Time, out any, err error) {
	tabID := ""
	if m, ok := out.(map[string]any); ok {
		tabID = str(m["tabId"])
	}
	s.mu.Lock()
	if tabID != "" {
		act.TabID = tabID
	}
	if act.TabID == "" {
		act.TabID = s.activeID
	}
	act.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		act.Status = "error"
		act.Error = clipText(err.Error(), 1000)
	} else {
		act.Status = "ok"
	}
	t := s.tabs[act.TabID]
	s.mu.Unlock()

	if t != nil {
		t.mu.Lock()
		t.lastUsed = time.Now()
		url, title := t.url, t.title
		t.mu.Unlock()
		s.mu.Lock()
		act.URL, act.Title = clipText(url, 1000), clipText(title, 512)
		s.mu.Unlock()
	}
}

// ---- 工具 ----

func tabID(n int64) string {
	return fmt.Sprintf("t%d", n)
}

func atoiDefault(s string, def int) int {
	if strings.TrimSpace(s) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", x)
	}
}

func numOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	default:
		n, _ := strconv.Atoi(strings.TrimSpace(str(v)))
		return n
	}
}

func boolOf(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(x))
		return b
	default:
		return false
	}
}

func stringsOf(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s := strings.TrimSpace(str(it)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		return []string{x}
	default:
		return nil
	}
}
