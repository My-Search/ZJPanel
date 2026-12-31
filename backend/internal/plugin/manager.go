package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/traefik/yaegi/interp"
	"github.com/traefik/yaegi/stdlib"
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
	cronIDs      []any
	mcpNames     []string
	manifest     *Manifest
	badge        int                   // 侧栏菜单角标（运行时状态，不落库）
	imcp         *inheritedmcp.Runtime // 插件继承的远程 MCP（官方 MCP 等）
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

	mu       sync.RWMutex
	running  map[string]*runtime
	builtins map[string]func() sdk.Plugin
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
		running: map[string]*runtime{}, builtins: map[string]func() sdk.Plugin{},
	}
}

// RegisterBuiltin 注册编译内置插件（与外部插件同一接口）。
func (m *Manager) RegisterBuiltin(p sdk.Plugin) {
	meta := p.Meta()
	m.builtins[meta.ID] = func() sdk.Plugin { return p }
}

// ---- Manifest ----

func loadManifest(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		return nil, fmt.Errorf("缺少 plugin.yaml")
	}
	return parseManifestBytes(b)
}

// ---- 生命周期 ----

// StartAll 启动时恢复已启用插件。
func (m *Manager) StartAll() {
	// 内置插件开箱即用：无 DB 记录时自动创建并启用（用户手动停用过则尊重其选择）
	for id := range m.builtins {
		var cnt int64
		m.db.Model(&model.PluginRecord{}).Where("plugin_id = ?", id).Count(&cnt)
		if cnt == 0 {
			if err := m.Enable(id); err != nil {
				slog.Error("内置插件启用失败", "id", id, "err", err)
			}
		}
	}
	var recs []model.PluginRecord
	m.db.Where("enabled = ?", true).Find(&recs)
	for _, r := range recs {
		m.mu.RLock()
		_, alreadyRunning := m.running[r.PluginID]
		m.mu.RUnlock()
		if alreadyRunning {
			continue // 自动启用环节已拉起，避免重复 Enable 误标停用
		}
		if err := m.Enable(r.PluginID); err != nil {
			slog.Error("插件启动失败", "id", r.PluginID, "err", err)
			m.db.Model(&r).Update("enabled", false)
		}
	}
	slog.Info("插件管理器就绪", "内置", len(m.builtins))
}

// Enable 启用插件：内置直接构造；外部从 DataDir/plugins/<id>/main.go 经 Yaegi 加载。
func (m *Manager) Enable(id string) error {
	if !ValidID(id) {
		return fmt.Errorf("非法插件 ID: %q", id)
	}
	m.mu.Lock()
	if _, ok := m.running[id]; ok {
		m.mu.Unlock()
		return fmt.Errorf("插件已在运行")
	}
	m.mu.Unlock()

	var (
		p   sdk.Plugin
		mf  *Manifest
		err error
	)
	if ctor, ok := m.builtins[id]; ok {
		p = ctor()
		meta := p.Meta()
		mf = &Manifest{
			ID: meta.ID, Name: meta.Name, Version: meta.Version, Description: meta.Description,
			MCPToolsSummary: meta.MCPToolsSummary, Permissions: meta.Permissions, I18n: meta.I18n,
		}
		// 内置插件菜单贡献：sdk.Meta.Menu 转为 Manifest.Menu（外部插件由 plugin.yaml 提供）
		for _, mn := range meta.Menu {
			mf.Menu = append(mf.Menu, struct {
				Title string `yaml:"title" json:"title"`
				Icon  string `yaml:"icon" json:"icon"`
				Path  string `yaml:"path" json:"path"`
			}{Title: mn.Title, Icon: mn.Icon, Path: mn.Path})
		}
	} else {
		dir := m.extDir(id)
		if _, err := os.Stat(dir); err != nil {
			return fmt.Errorf("插件目录不存在: %s", dir)
		}
		mf, err = loadManifestDir(dir)
		if err != nil {
			return err
		}
		p, err = m.loadExternal(id, dir)
		if err != nil {
			return fmt.Errorf("插件加载失败: %w", err)
		}
	}

	rt := &runtime{id: id, p: p, manifest: mf, ctx: &ctxImpl{mgr: m, id: id, rt: nil}}
	rt.ctx.rt = rt
	rt.imcp = inheritedmcp.New(id, mf.Name, filepath.Join(m.cfg.DataDir, "plugins-data", id), m.mcp)
	if err := safeInit(p, rt.ctx); err != nil {
		rt.imcp.Stop()
		return fmt.Errorf("OnInit 失败: %w", err)
	}

	m.mu.Lock()
	m.running[id] = rt
	m.mu.Unlock()
	// 先用磁盘快照注册工具，再异步刷新；不阻塞面板启动。
	rt.imcp.Start()

	// DB 记录
	var rec model.PluginRecord
	err = m.db.Where("plugin_id = ?", id).First(&rec).Error
	if err != nil {
		rec = model.PluginRecord{PluginID: id, Name: mf.Name, Version: mf.Version, Enabled: true, Builtin: m.isBuiltin(id), Manifest: ""}
		m.db.Create(&rec)
	} else {
		m.db.Model(&rec).Updates(map[string]any{"enabled": true, "name": mf.Name, "version": mf.Version})
	}
	slog.Info("插件已启用", "id", id, "version", mf.Version)
	m.bus.Publish("plugin.enabled", map[string]any{"id": id})
	return nil
}

func safeInit(p sdk.Plugin, ctx sdk.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return p.OnInit(ctx)
}

// Disable 停用插件：OnShutdown + 回收全部扩展点。
func (m *Manager) Disable(id string) error {
	m.mu.Lock()
	rt, ok := m.running[id]
	if ok {
		delete(m.running, id)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("插件未运行")
	}
	func() {
		defer func() { _ = recover() }()
		rt.p.OnShutdown()
	}()
	for _, cid := range rt.cronIDs {
		m.rmCron(cid)
	}
	if rt.imcp != nil {
		rt.imcp.Stop()
	}
	m.mcp.UnregisterByOwner(id)
	m.dns.UnregisterByOwner(id)
	m.tgt.UnregisterByOwner(id)
	m.db.Model(&model.PluginRecord{}).Where("plugin_id = ?", id).Update("enabled", false)
	slog.Info("插件已停用", "id", id)
	m.bus.Publish("plugin.disabled", map[string]any{"id": id})
	return nil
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

// StopAll 面板退出时回收全部运行中插件的运行时资源（OnShutdown + cron/MCP/证书注册项），
// 但不改 DB 的 enabled 状态——下次启动仍按用户原有启用集恢复。
func (m *Manager) StopAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.running))
	rts := make(map[string]*runtime, len(m.running))
	for id, rt := range m.running {
		ids = append(ids, id)
		rts[id] = rt
	}
	m.running = map[string]*runtime{}
	m.mu.Unlock()
	for _, id := range ids {
		rt := rts[id]
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = recover() }()
			rt.p.OnShutdown()
		}()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			slog.Warn("插件 OnShutdown 超时，跳过", "id", id)
		}
		for _, cid := range rt.cronIDs {
			m.rmCron(cid)
		}
		if rt.imcp != nil {
			rt.imcp.Stop()
		}
		m.mcp.UnregisterByOwner(id)
		m.dns.UnregisterByOwner(id)
		m.tgt.UnregisterByOwner(id)
		slog.Info("插件运行时已回收", "id", id)
	}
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
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	// MCPToolsSummary 收纳组说明（只描述 MCP 工具面），与 Description 分开暴露。
	MCPToolsSummary string           `json:"mcpToolsSummary,omitempty"`
	Enabled         bool             `json:"enabled"`
	Builtin         bool             `json:"builtin"`
	Running         bool             `json:"running"`
	Menu            []sdk.Menu       `json:"menu,omitempty"`
	Settings        []sdk.SettingDef `json:"settings,omitempty"`
	// InheritedMCP 插件继承的远程 MCP 同步状态（仅运行中的插件有值）。
	InheritedMCP []inheritedmcp.Status `json:"inheritedMcp,omitempty"`
}

// List 插件清单（默认中文；内部管理场景兼容旧调用）。
func (m *Manager) List() []PluginInfo { return m.list("") }

// ListLocalized 按界面语言返回插件清单（名称/描述/菜单/设置项均已本地化）。
func (m *Manager) ListLocalized(loc i18n.Locale) []PluginInfo { return m.list(loc) }

func (m *Manager) list(loc i18n.Locale) []PluginInfo {
	m.mu.RLock()
	running := map[string]*runtime{}
	for k, v := range m.running {
		running[k] = v
	}
	m.mu.RUnlock()

	out := []PluginInfo{}
	seen := map[string]bool{}
	add := func(meta sdk.Meta, builtin, enabled, isRunning bool) {
		if seen[meta.ID] {
			return
		}
		seen[meta.ID] = true
		if loc != "" {
			meta = localizeMeta(meta, loc)
		}
		var imcpStatus []inheritedmcp.Status
		if rt := running[meta.ID]; rt != nil && rt.imcp != nil {
			imcpStatus = rt.imcp.Statuses()
		}
		out = append(out, PluginInfo{
			ID: meta.ID, Name: meta.Name, Version: meta.Version, Description: meta.Description,
			MCPToolsSummary: meta.MCPToolsSummary,
			Enabled:         enabled, Builtin: builtin, Running: isRunning,
			Menu: meta.Menu, Settings: meta.Settings,
			InheritedMCP: imcpStatus,
		})
	}
	// 内置（含未启用的）
	for id, ctor := range m.builtins {
		var enabled bool
		m.db.Model(&model.PluginRecord{}).Select("enabled").Where("plugin_id = ?", id).Scan(&enabled)
		meta := ctor().Meta()
		_, isRunning := running[id]
		add(meta, true, enabled, isRunning)
	}
	// 外部目录
	entries, _ := os.ReadDir(m.extRoot())
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if seen[e.Name()] {
			continue
		}
		mf, err := loadManifest(m.extDir(e.Name()))
		if err != nil {
			continue
		}
		var enabled bool
		m.db.Model(&model.PluginRecord{}).Select("enabled").Where("plugin_id = ?", e.Name()).Scan(&enabled)
		_, isRunning := running[e.Name()]
		add(sdk.Meta{ID: mf.ID, Name: mf.Name, Version: mf.Version, Description: mf.Description, I18n: mf.I18n}, false, enabled, isRunning)
	}
	return out
}

func (m *Manager) extRoot() string {
	return filepath.Join(m.cfg.DataDir, "plugins")
}

// InstallZip 安装外部插件 zip（plugin.yaml + main.go + 可选 dist/）。
func (m *Manager) InstallZip(data []byte) (string, error) {
	dir, id, err := unzipPlugin(data, m.extRoot())
	if err != nil {
		return "", err
	}
	if _, err := loadManifest(dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "main.go")); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("缺少 main.go")
	}
	var rec model.PluginRecord
	if err := m.db.Where("plugin_id = ?", id).First(&rec).Error; err == nil {
		return id, fmt.Errorf("插件 %s 已存在（版本 %s），请先卸载或直接启用", id, rec.Version)
	}
	m.db.Create(&model.PluginRecord{PluginID: id, Name: id, Version: "", Enabled: false, Builtin: false})
	return id, nil
}

// Uninstall 卸载外部插件（先停用再删目录与记录）。
func (m *Manager) Uninstall(id string) error {
	if !ValidID(id) {
		return fmt.Errorf("非法插件 ID: %q", id)
	}
	if m.isBuiltin(id) {
		return fmt.Errorf("内置插件不可卸载")
	}
	_ = m.Disable(id)
	m.db.Where("plugin_id = ?", id).Delete(&model.PluginRecord{})
	m.db.Where("plugin_id = ?", id).Delete(&model.PluginSetting{})
	return os.RemoveAll(m.extDir(id))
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
	if !ok {
		http.Error(w, "插件未启用: "+id, http.StatusNotFound)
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
			re.Handler(w, r)
			return
		}
	}
	http.Error(w, "路由不存在", http.StatusNotFound)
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
// 内置插件优先读源码树 assets/<id>/dist（随镜像分发，编译期内嵌目录），缺失再回退数据目录。
func (m *Manager) ServeAsset(w http.ResponseWriter, r *http.Request, id, path string) {
	if !ValidID(id) {
		http.Error(w, "非法插件 ID", http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	// 协商缓存：禁用浏览器启发式缓存（无 Cache-Control 时浏览器会按 Last-Modified 推算保鲜期，
	// 面板升级后 iframe 仍可能吃到旧 HTML）；每次带 If-Modified-Since 协商，未变更走 304。
	w.Header().Set("Cache-Control", "no-cache")
	roots := []string{filepath.Join(m.cfg.AppDir, "plugin-assets", id, "dist"), filepath.Join(m.extDir(id), "dist")}
	// 未启用也允许加载资产页面（页面内可提示）
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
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
	}
	http.Error(w, "插件页面不存在（dist/index.html 缺失）", http.StatusNotFound)
}

// SetMenuBadge 更新插件菜单角标（由插件经 ctx.SetMenuBadge 调用）。
// 只在运行中的插件上生效，同一数值不重复推送；count<=0 清除。
func (m *Manager) SetMenuBadge(id string, count int) {
	switch {
	case count < 0:
		count = 0
	case count > 999:
		count = 999 // 前端超 99 显示 99+，后端仍保留精确值的上限，避免异常数值撑破角标
	}
	m.mu.Lock()
	rt := m.running[id]
	if rt == nil || rt.badge == count {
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
		if rt.manifest == nil {
			continue
		}
		for _, mi := range rt.manifest.Menu {
			out = append(out, map[string]any{
				"pluginId": id, "title": localizeMenuTitle(id, mi.Title, mi.Path, rt.manifest.I18n, loc),
				"icon": mi.Icon, "path": mi.Path, "badge": badges[id],
			})
		}
	}
	return out
}

// ---- Yaegi 加载 ----

func (m *Manager) loadExternal(id, dir string) (sdk.Plugin, error) {
	src, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		return nil, err
	}
	i := interp.New(interp.Options{})
	if err := i.Use(stdlib.Symbols); err != nil {
		return nil, err
	}
	if err := i.Use(sdkExports()); err != nil {
		return nil, err
	}
	if _, err := i.Eval(string(src)); err != nil {
		return nil, fmt.Errorf("main.go 解析失败: %w", err)
	}
	v, err := i.Eval("main.New")
	if err != nil {
		return nil, fmt.Errorf("找不到 main.New(): %w", err)
	}
	p, ok := v.Interface().(sdk.Plugin)
	if !ok {
		return nil, fmt.Errorf("main.New() 未返回 plugin.Plugin 实现")
	}
	return p, nil
}

// sdkExports 把 SDK 类型导出给解释器（Yaegi Exports 惯例：类型用 (*T)(nil) 标记）。
func sdkExports() interp.Exports {
	return interp.Exports{
		"zjpanel/backend/sdk/plugin": map[string]reflect.Value{
			"Plugin":       reflect.ValueOf((*sdk.Plugin)(nil)),
			"Meta":         reflect.ValueOf((*sdk.Meta)(nil)),
			"MetaI18n":     reflect.ValueOf((*sdk.MetaI18n)(nil)),
			"SettingI18n":  reflect.ValueOf((*sdk.SettingI18n)(nil)),
			"Menu":         reflect.ValueOf((*sdk.Menu)(nil)),
			"SettingDef":   reflect.ValueOf((*sdk.SettingDef)(nil)),
			"FieldDef":     reflect.ValueOf((*sdk.FieldDef)(nil)),
			"InheritedMCP": reflect.ValueOf((*sdk.InheritedMCP)(nil)),
			"Context":      reflect.ValueOf((*sdk.Context)(nil)),
			"DNSProvider":  reflect.ValueOf((*sdk.DNSProvider)(nil)),
			"DeployArgs":   reflect.ValueOf((*sdk.DeployArgs)(nil)),
			// 哨兵错误变量：Yaegi 惯例用可寻址的 Elem 值导出
			"ErrExecTimeout": reflect.ValueOf(&sdk.ErrExecTimeout).Elem(),
			"ErrExecStopped": reflect.ValueOf(&sdk.ErrExecStopped).Elem(),
		},
	}
}

var _ = json.Marshal
var _ = fmt.Sprintf
