package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/mod/semver"
	"gorm.io/gorm"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/inheritedmcp"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin/worker"
	"zjpanel/backend/internal/ws"
	sdk "zjpanel/backend/sdk/plugin"
)

// Manager 插件运行时：内置注册 + 外部目录（Yaegi 加载）+ 扩展点接线。
// 生命周期：enable → Meta/OnInit（声明路由/cron/MCP/事件/证书注册项）→ disable → OnShutdown 全量回收。

type routeEntry struct {
	Method  string
	Path    string
	Handler http.HandlerFunc
}

type runtime struct {
	id           string
	p            sdk.Plugin
	ctx          *ctxImpl
	routes       []routeEntry
	publicRoutes []routeEntry // 免鉴权公开路由（/api/pub/plugin/<id>/）
	contributions
	scope    ResourceScope
	health   callbackTracker
	active   atomic.Bool
	started  time.Time
	stop     context.CancelFunc
	lifetime context.Context
	bundle   *bundle
	instance string // 外部页面与其获批时的运行实例绑定，不是鉴权凭证
	logs     *logBuffer
	manifest *Manifest
	badge    int                   // 侧栏菜单角标（运行时状态，不落库）
	imcp     *inheritedmcp.Runtime // 插件继承的远程 MCP（官方 MCP 等）
}

type Manager struct {
	cfg     *pkg.Config
	db      *gorm.DB
	box     *pkg.SecretBox
	bus     *bus.Bus
	mcp     *mcp.Registry
	dns     *certdns.DNSRegistry
	tgt     *targets.TargetRegistry
	addCron func(spec string, fn func()) any
	rmCron  func(id any)
	notify  *notify.Service // 统一通知（SetNotify 注入；nil 时插件 Notify 为空操作）
	hub     *ws.Hub         // 菜单角标实时推送（SetHub 注入；nil 时只靠下次 /menu 拉取）
	agent   agentExec       // 主机 Agent 执行通道（SetAgent 注入；nil 或主机离线时回退 SSH）

	ops          sync.Mutex // 写操作串行化；严禁在持有 mu 时运行插件代码
	stopped      bool
	recoveries   map[string]*recovery
	restartDelay time.Duration
	status       map[string]RuntimeStatus
	logs         map[string]*logBuffer
	mu           sync.RWMutex
	draining     map[string]<-chan struct{}
	running      map[string]*runtime
	builtins     map[string]func() sdk.Plugin

	updatesMu      sync.Mutex
	updatesFetchMu sync.Mutex
	updates        map[string]PluginUpdate
	updatesAt      time.Time
	autoStop       chan struct{}
	autoOnce       sync.Once
}

// SetNotify 注入统一通知服务（须在 StartAll 之前调用）。
func (m *Manager) SetNotify(n *notify.Service) { m.notify = n }

// SetHub 注入 WS 广播器：插件菜单角标变化时实时推给已打开的面板页面。
func (m *Manager) SetHub(h *ws.Hub) { m.hub = h }

func New(cfg *pkg.Config, db *gorm.DB, box *pkg.SecretBox, b *bus.Bus, mcpReg *mcp.Registry,
	dnsReg *certdns.DNSRegistry, tgtReg *targets.TargetRegistry,
	addCron func(string, func()) any, rmCron func(any)) *Manager {
	return &Manager{
		cfg: cfg, db: db, box: box, bus: b, mcp: mcpReg, dns: dnsReg, tgt: tgtReg,
		addCron: addCron, rmCron: rmCron,
		status: map[string]RuntimeStatus{}, recoveries: map[string]*recovery{}, restartDelay: time.Second,
		draining: map[string]<-chan struct{}{}, logs: map[string]*logBuffer{}, running: map[string]*runtime{}, builtins: map[string]func() sdk.Plugin{},
		updates: map[string]PluginUpdate{}, autoStop: make(chan struct{}),
	}
}

// RegisterBuiltin 注册工厂，重启不能复用旧实例的连接、任务和闭包。
func (m *Manager) RegisterBuiltin(ctor func() sdk.Plugin) {
	m.builtins[ctor().Meta().ID] = ctor
}

// SyncInheritedMCP 手动重新拉取某插件继承 MCP 的工具清单（插件须处于运行中）。
func (m *Manager) SyncInheritedMCP(ctx context.Context, id, serverID string) (inheritedmcp.Status, error) {
	m.mu.RLock()
	rt := m.running[id]
	m.mu.RUnlock()
	if rt == nil {
		return inheritedmcp.Status{}, fmt.Errorf("插件未运行: %s", id)
	}
	if rt.imcp == nil {
		return inheritedmcp.Status{}, fmt.Errorf("插件未声明继承 MCP: %s", id)
	}
	return rt.imcp.Sync(ctx, serverID)
}

func (m *Manager) isBuiltin(id string) bool {
	_, ok := m.builtins[id]
	return ok
}

func (m *Manager) extDir(id string) string {
	return filepath.Join(m.cfg.DataDir, "plugins", id)
}

// ---- 列表 / 安装 / 卸载 ----

type PluginInfo struct {
	RuntimeStatus
	Health            string            `json:"health,omitempty"`
	Callbacks         []CallbackHealth  `json:"callbacks,omitempty"`
	Verified          bool              `json:"verified"`
	PendingValidation bool              `json:"pendingValidation"`
	AutoRestart       bool              `json:"autoRestart"`
	Scope             ResourceScope     `json:"scope"`
	Draining          bool              `json:"draining,omitempty"`
	Permissions       []string          `json:"permissions,omitempty"`
	Signed            bool              `json:"signed,omitempty"`
	Approved          bool              `json:"approved"`
	Digest            string            `json:"digest,omitempty"`
	Source            string            `json:"source,omitempty"`
	APIVersion        int               `json:"apiVersion,omitempty"`
	Author            string            `json:"author,omitempty"`
	Dependencies      map[string]string `json:"dependencies,omitempty"`
	Started           *time.Time        `json:"started,omitempty"`
	RSS               uint64            `json:"rss,omitempty"`
	CPUMillis         uint64            `json:"cpuMillis,omitempty"`
	Problem           string            `json:"problem,omitempty"`
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Version           string            `json:"version"`
	Icon              string            `json:"icon,omitempty"`
	Repository        string            `json:"repository,omitempty"`
	Update            *PluginUpdate     `json:"update,omitempty"`
	Description       string            `json:"description"`
	// MCPToolsSummary 收纳组说明（只描述 MCP 工具面），与 Description 分开暴露。
	MCPToolsSummary string           `json:"mcpToolsSummary,omitempty"`
	Enabled         bool             `json:"enabled"`
	Builtin         bool             `json:"builtin"`
	Running         bool             `json:"running"`
	Menu            []sdk.Menu       `json:"menu,omitempty"`
	Settings        []sdk.SettingDef `json:"settings,omitempty"`
	// NotifyTypes 插件声明的通知类型（已在元数据中本地化）。
	NotifyTypes []sdk.NotifyType `json:"notifyTypes,omitempty"`
	// InheritedMCP 插件继承的远程 MCP 同步状态（仅运行中的插件有值）。
	InheritedMCP []inheritedmcp.Status `json:"inheritedMcp,omitempty"`
}

// NotifyTypeDecls 返回所有已安装插件声明的通知类型（含停用插件），供统一通知设置聚合。
// 类型 key 统一为 "<插件ID>.<声明key>"；SourceName 使用当前语言下的插件名称。
func (m *Manager) NotifyTypeDecls(loc i18n.Locale) []notify.TypeDef {
	out := []notify.TypeDef{}
	for _, info := range m.list(loc) {
		for _, t := range info.NotifyTypes {
			level := t.Level
			if level != "warn" && level != "error" {
				level = "info"
			}
			out = append(out, notify.TypeDef{
				Key: info.ID + "." + t.Key, Source: info.ID, SourceName: info.Name,
				Title: t.Title, Description: t.Description, Level: level, Default: t.Default,
			})
		}
	}
	return out
}

// List 插件清单（默认中文；内部管理场景兼容旧调用）。
func (m *Manager) List() []PluginInfo { return m.list("") }

// ListLocalized 按界面语言返回插件清单（名称/描述/菜单/设置项均已本地化）。
func (m *Manager) ListLocalized(loc i18n.Locale) []PluginInfo { return m.list(loc) }

func (m *Manager) list(loc i18n.Locale) []PluginInfo {
	m.mu.RLock()
	running := map[string]*runtime{}
	for k, v := range m.running {
		if v.active.Load() {
			running[k] = v
		}
	}
	m.mu.RUnlock()

	var records []model.PluginRecord
	m.db.Find(&records)
	byID := map[string]model.PluginRecord{}
	for _, r := range records {
		byID[r.PluginID] = r
	}
	out := []PluginInfo{}
	updates := m.updatesSnapshot()
	add := func(mf *Manifest, builtin bool, b *bundle, problem string) {
		digest := ""
		signed := false
		if b != nil {
			digest = b.digest
			signed = b.signature != "" && verifySignature([]byte(digest), b.signature) == nil
		}
		meta := mf.Meta
		if loc != "" {
			meta = localizeMeta(meta, loc)
		}
		rec := byID[meta.ID]
		rt := running[meta.ID]
		icon := meta.Icon
		if icon == "" && len(meta.Menu) > 0 {
			icon = meta.Menu[0].Icon
		}
		info := PluginInfo{ID: meta.ID, Name: meta.Name, Version: meta.Version, Icon: icon, Repository: mf.Repository, Description: meta.Description, MCPToolsSummary: meta.MCPToolsSummary,
			Enabled: rec.Enabled, Draining: m.isDraining(meta.ID), Running: rt != nil, Builtin: builtin, Menu: meta.Menu, Settings: meta.Settings, Permissions: meta.Permissions, NotifyTypes: meta.NotifyTypes,
			APIVersion: mf.APIVersion, Author: mf.Author, Dependencies: mf.Dependencies, Approved: builtin || digest != "" && digest == rec.ApprovedDigest,
			Digest: digest, Signed: signed, Source: rec.Source, Problem: problem}
		if problem == "invalid_package" {
			info.Digest = rec.PackageDigest
		} // 历史回退核对已提交的摘要，不能用损坏文件重新授权。
		if u, ok := updates[meta.ID]; ok && !builtin && semver.Compare(version(u.Version), version(meta.Version)) > 0 {
			info.Update = &u
		}
		info.Verified, info.PendingValidation = rec.Verified, rec.FallbackID != 0
		info.AutoRestart = !builtin && !rec.ManualRestart
		info.RuntimeStatus = m.runtimeStatus(meta.ID)
		if scope, err := parseScope(rec.ResourceScope); err == nil {
			info.Scope = scope
		} else {
			info.Problem = "invalid_scope"
		}
		if info.State == "" {
			info.State = "disabled"
			if rec.Enabled {
				info.State = "failed"
			}
		}
		if info.Draining {
			info.State = "draining"
		}
		if rt != nil {
			info.State = "running"
			info.Health, info.Callbacks = rt.health.snapshot()
			info.InheritedMCP = rt.imcp.Statuses()
			info.Started = &rt.started
			if p, ok := rt.p.(*worker.Proxy); ok {
				info.RSS, info.CPUMillis = p.Stats()
			}
		}
		out = append(out, info)
	}
	for _, ctor := range m.builtins {
		add(&Manifest{Meta: ctor().Meta(), APIVersion: 1}, true, nil, "")
	}
	entries, _ := os.ReadDir(m.extRoot())
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !ValidID(id) || m.isBuiltin(id) {
			continue
		}
		if rt := running[id]; rt != nil && rt.bundle != nil {
			add(rt.manifest, false, rt.bundle, "")
			continue
		}
		b, err := readBundle(m.extDir(id))
		if err != nil || b.mf.ID != id || byID[id].PackageDigest != "" && byID[id].PackageDigest != b.digest {
			add(&Manifest{Meta: sdk.Meta{ID: id, Name: id, Version: byID[id].Version}}, false, nil, "invalid_package")
			continue
		}
		add(b.mf, false, b, "")
	}
	slices.SortFunc(out, func(a, b PluginInfo) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (m *Manager) extRoot() string {
	return filepath.Join(m.cfg.DataDir, "plugins")
}

// ---- 运行时接线：路由 / 菜单 / 资产 ----

// DispatchPublicRoute 免鉴权公开路由派发：/api/pub/plugin/:id/*path。
func (m *Manager) DispatchPublicRoute(w http.ResponseWriter, r *http.Request, id, path string) {
	m.dispatch(w, r, id, path, true)
}

// DispatchRoute gin 动态派发：/api/plugin/:id/*path。
func (m *Manager) DispatchRoute(w http.ResponseWriter, r *http.Request, id, path string) {
	m.dispatch(w, r, id, path, false)
}

// dispatch 统一派发：剥离前缀后的子路径经 X-Plugin-Path 头传给插件 handler
// （handler 内用 r.URL.Path 只能拿到完整原始路径，无法得知自身挂载前缀）。
func (m *Manager) dispatch(w http.ResponseWriter, r *http.Request, id, path string, public bool) {
	m.mu.RLock()
	rt, ok := m.running[id]
	m.mu.RUnlock()
	if !ok || !rt.active.Load() {
		http.Error(w, i18n.L("plugin.admin.error.stopped", nil)+": "+id, http.StatusNotFound)
		return
	}
	if !public && rt.bundle != nil && !rt.acceptsPage(w, r.Header.Get("X-ZJPanel-Plugin-Instance")) {
		return
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	r.Header.Set("X-Plugin-Path", path)
	r.Header.Set("X-Plugin-Id", id)
	routes := rt.routes
	if public {
		routes = rt.publicRoutes
	}
	for _, re := range routes {
		if re.Method != "*" && !strings.EqualFold(re.Method, r.Method) {
			continue
		}
		if matchRoute(re.Path, path) {
			ctx, cancel := context.WithCancel(r.Context())
			stop := context.AfterFunc(rt.lifetime, cancel)
			defer stop()
			defer cancel()
			re.Handler(w, r.WithContext(ctx))
			return
		}
	}
	http.Error(w, i18n.L("plugin.admin.error.route", nil), http.StatusNotFound)
}

func matchRoute(pattern, path string) bool {
	if pattern == path {
		return true
	}
	// 按段匹配：* 匹配单个段，尾缀 * 匹配剩余全部（如 /hooks/*/run、/hook/*）
	ps := strings.Split(strings.Trim(pattern, "/"), "/")
	xs := strings.Split(strings.Trim(path, "/"), "/")
	for i, seg := range ps {
		if seg == "*" {
			if i == len(ps)-1 {
				return i < len(xs) // 尾通配：至少要有一段
			}
			if i >= len(xs) {
				return false
			}
			continue
		}
		if i >= len(xs) || ps[i] != xs[i] {
			return false
		}
	}
	return len(ps) == len(xs)
}

// ServeAsset 插件静态资产（前端页面，iframe 承载）：/plugin-assets/<id>/<path>。
// 内置插件只读随镜像分发的页面；外部插件只能访问已授权、运行中的包快照。
func (m *Manager) ServeAsset(w http.ResponseWriter, r *http.Request, id, path string) {
	if !ValidID(id) {
		http.Error(w, i18n.L("plugin.admin.error.id", nil), http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	// 协商缓存：禁用浏览器启发式缓存（无 Cache-Control 时浏览器会按 Last-Modified 推算保鲜期，
	// 面板升级后 iframe 仍可能吃到旧 HTML）；每次带 If-Modified-Since 协商，未变更走 304。
	w.Header().Set("Cache-Control", "no-cache")
	if !m.isBuiltin(id) {
		m.serveExternal(w, r, id, path)
		return
	}
	cleanRoot := filepath.Join(m.cfg.AppDir, "plugin-assets", id, "dist")
	full := filepath.Clean(filepath.Join(cleanRoot, filepath.Clean("/"+path)))
	if strings.HasPrefix(full, cleanRoot+string(os.PathSeparator)) {
		if fi, err := os.Stat(full); err == nil && !fi.IsDir() {
			http.ServeFile(w, r, full)
			return
		}
	}
	index := filepath.Join(cleanRoot, "index.html")
	if _, err := os.Stat(index); err == nil {
		http.ServeFile(w, r, index)
		return
	}
	http.Error(w, i18n.L("plugin.admin.error.asset", nil), http.StatusNotFound)
}

// SetMenuBadge 更新插件菜单角标（由插件经 ctx.SetMenuBadge 调用）。
// 只在运行中的插件上生效，同一数值不重复推送；count<=0 清除。
func (m *Manager) setMenuBadge(instance *runtime, count int) {
	id := instance.id
	switch {
	case count < 0:
		count = 0
	case count > 999:
		count = 999 // 前端超 99 显示 99+，后端仍保留精确值的上限，避免异常数值撑破角标
	}
	m.mu.Lock()
	rt := m.running[id]
	// OnInit 可以预置初始角标，只有事务成功并发布实例后菜单才会看到它。
	if rt == nil && instance.lifetime.Err() == nil {
		instance.badge = count
		m.mu.Unlock()
		return
	}
	if rt != instance || rt.badge == count {
		m.mu.Unlock()
		return
	}
	rt.badge = count
	m.mu.Unlock()
	m.broadcastMenuBadge(id, count)
}

func (m *Manager) broadcastMenuBadge(id string, count int) {
	if m.hub == nil {
		return
	}
	b, err := json.Marshal(map[string]any{"pluginId": id, "badge": count})
	if err != nil {
		return
	}
	// topic plugin-menu：前端 store 收到后只改对应插件的角标，不重拉整个菜单。
	m.hub.Broadcast("plugin-menu", b)
}

// MenuItems 已启用插件的菜单贡献（前端侧边栏渲染），标题按界面语言覆盖。
func (m *Manager) MenuItems(loc i18n.Locale) []map[string]any {
	out := []map[string]any{}
	m.mu.RLock()
	ids := make([]string, 0, len(m.running))
	for id := range m.running {
		ids = append(ids, id)
	}
	rts := map[string]*runtime{}
	badges := map[string]int{}
	for id, rt := range m.running {
		rts[id] = rt
		badges[id] = rt.badge
	}
	m.mu.RUnlock()
	sortStrings(ids)
	for _, id := range ids {
		rt := rts[id]
		if rt.manifest == nil || !rt.active.Load() {
			continue
		}
		for _, mi := range rt.manifest.Menu {
			out = append(out, map[string]any{
				"pluginId": id, "title": localizeMenuTitle(id, mi.Title, mi.Path, rt.manifest.I18n, loc),
				"icon": mi.Icon, "path": mi.Path, "badge": badges[id],
				"external": rt.bundle != nil, "permissions": rt.manifest.Permissions, "instance": rt.instance, "hostIds": rt.scope.Hosts,
			})
		}
	}
	return out
}
