package extmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/pkg"
)

const (
	circuitThreshold = 3
	circuitCooldown  = 60 * time.Second
	maxServers       = 20
	maxDescRunes     = 600
	syncStaleAfter   = 7 * 24 * time.Hour
)

// Tool 暴露给 Agent 的外部工具（含防御门控所需的 Mutating 与来源信息）。
type Tool struct {
	Name       string // 暴露名 ext_<serverId>_<tool>
	Remote     string // 远端原始工具名
	ServerID   string
	ServerName string
	Desc       string
	Schema     map[string]any
	Mutating   bool
	ReadOnly   bool
	// AllowBackgroundAuto 后台会话（巡检/事件）是否允许直接执行该处置类工具。
	AllowBackgroundAuto bool
}

// CacheEntry 单个 Server 的工具快照与同步状态。
type CacheEntry struct {
	SyncedAt   time.Time  `json:"syncedAt"`
	Protocol   string     `json:"protocol"`
	ServerName string     `json:"serverName"`
	Error      string     `json:"error"`
	Tools      []ToolSpec `json:"tools"`
}

// Cache 工具快照（派生数据，文件损坏可丢弃重建）。
type Cache struct {
	Version int                   `json:"version"`
	Servers map[string]CacheEntry `json:"servers"`
}

// StatusView 前端展示的同步/熔断状态。
type StatusView struct {
	SyncedAt         time.Time `json:"syncedAt"`
	Protocol         string    `json:"protocol"`
	ServerName       string    `json:"serverName"`
	ToolCount        int       `json:"toolCount"`
	ReadOnlyCount    int       `json:"readOnlyCount"`
	Error            string    `json:"error"`
	Stale            bool      `json:"stale"`
	CircuitOpenUntil time.Time `json:"circuitOpenUntil"`
	LastCallError    string    `json:"lastCallError"`
}

// ServerView 脱敏配置视图（不返回 Token / SecretHeaders 值）。
type ServerView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`

	Transport string `json:"transport"`
	URL       string `json:"url"`
	// stdio
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Cwd           string            `json:"cwd"`
	Env           map[string]string `json:"env"`
	SecretEnvKeys []string          `json:"secretEnvKeys"`

	AuthMode         string            `json:"authMode"`
	AuthHeader       string            `json:"authHeader"`
	TokenSet         bool              `json:"tokenSet"`
	Headers          map[string]string `json:"headers"`
	SecretHeaderKeys []string          `json:"secretHeaderKeys"`

	TimeoutSec   int    `json:"timeoutSec"`
	Proxy        string `json:"proxy"`
	AllowPrivate bool   `json:"allowPrivate"`

	ToolMode            string   `json:"toolMode"`
	EnabledTools        []string `json:"enabledTools"`
	ReadOnlyTools       []string `json:"readOnlyTools"`
	AllowBackgroundAuto bool     `json:"allowBackgroundAuto"`

	Status StatusView `json:"status"`
}

// ToolOption 测试/拉取工具返回的候选项（annotations 仅作勾选建议）。
type ToolOption struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	Enabled         bool   `json:"enabled"`
	ReadOnly        bool   `json:"readOnly"`
}

// TestResult 连通性测试/草稿拉取结果。
type TestResult struct {
	OK         bool         `json:"ok"`
	Error      string       `json:"error,omitempty"`
	Protocol   string       `json:"protocol,omitempty"`
	ServerName string       `json:"serverName,omitempty"`
	ElapsedMs  int64        `json:"elapsedMs"`
	Tools      []ToolOption `json:"tools"`
}

type runtimeState struct {
	failures    int
	openUntil   time.Time
	lastCallErr string
}

// Provider 外部 MCP 提供者：配置、工具快照、反向映射、客户端、熔断的统一入口。
type Provider struct {
	db        *gorm.DB
	box       *pkg.SecretBox
	cachePath string

	mu             sync.RWMutex
	cfg            Config
	cache          Cache
	tools          []Tool
	mapping        map[string]int
	clients        map[string]rpcClient
	runtime        map[string]*runtimeState
	cachePersistMu sync.Mutex // 串行化快照写入，避免多 Server 并发同步抢同一 .tmp
	startupMu      sync.Mutex
	startupCancel  context.CancelFunc
	startupWG      sync.WaitGroup
}

// New 创建 Provider（尚未加载配置；boot 装配后调用 Start 预热）。
func New(db *gorm.DB, box *pkg.SecretBox, dataDir string) *Provider {
	return &Provider{
		db: db, box: box,
		cachePath: filepath.Join(dataDir, CacheFile),
		cfg:       Config{Version: 1},
		cache:     Cache{Version: 1, Servers: map[string]CacheEntry{}},
		mapping:   map[string]int{},
		clients:   map[string]rpcClient{},
		runtime:   map[string]*runtimeState{},
	}
}

// Start 加载配置与磁盘快照并预热映射（重启后挂起的 confirm 确认单仍能找回目标工具），
// 随后在后台异步同步已启用的 Server（不阻塞启动；失败只记录状态）。
func (p *Provider) Start() {
	p.mu.Lock()
	p.cfg = loadConfig(p.db)
	p.cache = p.loadCache()
	p.rebuildLocked()
	p.mu.Unlock()
	p.syncEnabledAsync()
}

// ResetForTest 仅测试使用：替换配置并重建（不写库）。
func (p *Provider) ResetForTest(cfg Config) {
	p.mu.Lock()
	p.cfg = cfg
	p.rebuildLocked()
	p.mu.Unlock()
}

// SetCacheForTest 仅测试使用：注入工具快照并重建。
func (p *Provider) SetCacheForTest(entry CacheEntry, id string) {
	p.mu.Lock()
	if p.cache.Servers == nil {
		p.cache.Servers = map[string]CacheEntry{}
	}
	p.cache.Servers[id] = entry
	p.rebuildLocked()
	p.mu.Unlock()
}

// AllowStdio 是否允许 stdio 型 Server（全局高危开关）。
func (p *Provider) AllowStdio() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.AllowStdio
}

// View 脱敏配置 + 状态。
func (p *Provider) View() []ServerView {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]ServerView, 0, len(p.cfg.Servers))
	for _, s := range p.cfg.Servers {
		v := ServerView{
			ID: s.ID, Name: s.Name, Enabled: s.Enabled,
			Transport: s.Transport, URL: s.URL,
			Command: s.Command, Args: append([]string{}, s.Args...), Cwd: s.Cwd,
			Env: cloneMap(s.Env), SecretEnvKeys: secretKeys(s.SecretEnv),
			AuthMode: s.AuthMode, AuthHeader: s.AuthHeader,
			TokenSet:         s.Token != "",
			Headers:          cloneMap(s.Headers),
			SecretHeaderKeys: secretKeys(s.SecretHeaders),
			TimeoutSec:       s.TimeoutSec, Proxy: s.Proxy, AllowPrivate: s.AllowPrivate,
			ToolMode: s.ToolMode, EnabledTools: append([]string{}, s.EnabledTools...),
			ReadOnlyTools:       append([]string{}, s.ReadOnlyTools...),
			AllowBackgroundAuto: s.AllowBackgroundAuto,
		}
		v.Status = p.statusLocked(s)
		out = append(out, v)
	}
	return out
}

func (p *Provider) statusLocked(s Server) StatusView {
	entry := p.cache.Servers[s.ID]
	rt := p.runtime[s.ID]
	st := StatusView{
		SyncedAt:   entry.SyncedAt,
		Protocol:   entry.Protocol,
		ServerName: entry.ServerName,
		ToolCount:  len(entry.Tools),
		Error:      entry.Error,
	}
	for _, t := range entry.Tools {
		if s.ReadOnly(t.Name) {
			st.ReadOnlyCount++
		}
	}
	if s.Enabled && !entry.SyncedAt.IsZero() && time.Since(entry.SyncedAt) > syncStaleAfter {
		st.Stale = true
	}
	if rt != nil {
		st.CircuitOpenUntil = rt.openUntil
		st.LastCallError = rt.lastCallErr
	}
	return st
}

func secretKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// AllTools 全部已启用工具（供 confirm 模式确认表 / 工具清单使用）。
func (p *Provider) AllTools() []Tool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]Tool, len(p.tools))
	copy(out, p.tools)
	return out
}

// Tools 按防御模式与后台身份过滤后的工具（顺序与全量一致，保证 Prompt Cache 稳定）。
func (p *Provider) Tools(mode string, background bool) []Tool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]Tool, 0, len(p.tools))
	for _, t := range p.tools {
		if srv, ok := p.cfg.Find(t.ServerID); ok && srv.Transport == TransportStdio && !p.cfg.AllowStdio {
			continue
		}
		if mode == "observe" && t.Mutating {
			continue
		}
		if background && t.Mutating && !t.AllowBackgroundAuto {
			continue
		}
		out = append(out, t)
	}
	return out
}

// Lookup 按暴露名查工具。
func (p *Provider) Lookup(name string) (Tool, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	idx, ok := p.mapping[name]
	if !ok {
		return Tool{}, false
	}
	return p.tools[idx], true
}

// Call 执行外部工具。ctx 由 runner 传入，停止/立即发送会取消网络请求。
func (p *Provider) Call(ctx context.Context, name string, args map[string]any) (*mcp.ToolResult, error) {
	t, ok := p.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("外部工具不存在或已禁用: %s", name)
	}
	if err := p.circuitGuard(t.ServerID); err != nil {
		return nil, err
	}
	srv, c, err := p.clientFor(t.ServerID)
	if err != nil {
		p.markFailure(t.ServerID, err)
		return nil, err
	}
	headers, err := p.headersFor(srv, true)
	if err != nil {
		p.markFailure(t.ServerID, err)
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(srv.TimeoutSec)*time.Second)
	defer cancel()
	res, err := c.CallTool(callCtx, t.Remote, args, headers)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err() // 主动停止不算服务端故障
		}
		// 远端明确报「工具不存在」：刷新一次清单，不重放本次调用（可能是写操作）
		if errors.Is(err, ErrToolNotFound) {
			sctx, scancel := context.WithTimeout(ctx, 15*time.Second)
			_, syncErr := p.Sync(sctx, t.ServerID)
			scancel()
			if _, ok := p.Lookup(name); !ok {
				return nil, fmt.Errorf("该外部工具已被禁用或移除，无法继续执行: %s", name)
			}
			if syncErr != nil {
				return nil, fmt.Errorf("外部工具清单已过期且刷新失败: %v", syncErr)
			}
			return nil, fmt.Errorf("外部工具清单已更新，请重新调用: %s", name)
		}
		p.markFailure(t.ServerID, err)
		return nil, err
	}
	p.markSuccess(t.ServerID)
	return res, nil
}

// ImportJSON 解析常见 MCP JSON 并合并进配置。已有 ID 默认跳过，overwrite=true 时覆盖。
// 旧密钥（Token/敏感头/敏感环境变量）在覆盖且未显式提供时保持原值。
func (p *Provider) ImportJSON(raw string, opts ImportOptions) (ImportResult, error) {
	res := ImportResult{}
	servers, err := ParseImportJSON(raw)
	if err != nil {
		return res, err
	}
	p.mu.RLock()
	old := p.cfg
	p.mu.RUnlock()
	// 旧配置一律以「密钥留空」草稿参与合并，防止密文被二次加密
	drafts := make([]Server, 0, len(old.Servers)+len(servers))
	index := map[string]int{}
	for _, s := range old.Servers {
		d := s
		d.Token = ""
		d.SecretHeaders = nil
		d.SecretEnv = nil
		index[d.ID] = len(drafts)
		drafts = append(drafts, d)
	}
	for _, s := range servers {
		if opts.AllowPrivate {
			s.AllowPrivate = true
		}
		if i, ok := index[s.ID]; ok {
			if !opts.Overwrite {
				res.Skipped = append(res.Skipped, s.ID)
				continue
			}
			drafts[i] = s
			res.Updated = append(res.Updated, s.ID)
			continue
		}
		index[s.ID] = len(drafts)
		drafts = append(drafts, s)
		res.Added = append(res.Added, s.ID)
	}
	if len(res.Added) == 0 && len(res.Updated) == 0 {
		return res, nil
	}
	if err := p.SaveConfig(Config{Version: 1, AllowStdio: old.AllowStdio, Servers: drafts}); err != nil {
		return res, err
	}
	return res, nil
}

// Remove 删除 Server（兼容 Agent 工具调用）。
func (p *Provider) Remove(id string) error { return p.Delete(id) }

// Sync 强制刷新单个 Server 的工具快照；失败保留旧快照并记录错误。
func (p *Provider) Sync(ctx context.Context, id string) (StatusView, error) {
	p.mu.RLock()
	srv, ok := p.cfg.Find(id)
	p.mu.RUnlock()
	if !ok {
		return StatusView{}, fmt.Errorf("Server 不存在: %s", id)
	}
	if !srv.Enabled {
		return StatusView{}, fmt.Errorf("Server 未启用，请先启用")
	}
	_, c, err := p.clientFor(id)
	if err != nil {
		p.recordSyncError(id, err)
		return p.Status(id), err
	}
	headers, err := p.headersFor(srv, true)
	if err != nil {
		p.recordSyncError(id, err)
		return p.Status(id), err
	}
	syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tools, proto, err := c.ListTools(syncCtx, headers)
	if err != nil {
		p.recordSyncError(id, err)
		return p.Status(id), err
	}
	p.mu.Lock()
	entry := CacheEntry{SyncedAt: time.Now(), Protocol: proto, ServerName: srv.Name, Tools: tools}
	p.cache.Servers[id] = entry
	p.rebuildLocked()
	p.mu.Unlock()
	p.persistCache()
	return p.Status(id), nil
}

// Status 单个 Server 的状态。
func (p *Provider) Status(id string) StatusView {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if srv, ok := p.cfg.Find(id); ok {
		return p.statusLocked(srv)
	}
	return StatusView{}
}

// Test 连通性测试：支持未保存草稿；Token 留空且同 ID 已保存时复用旧密文。
func (p *Provider) Test(ctx context.Context, draft Server) TestResult {
	start := time.Now()
	res := TestResult{Tools: []ToolOption{}}
	if err := draft.Validate(); err != nil {
		res.Error = err.Error()
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	effective := draft
	var tokenSealed string
	tokenIsSealed := false
	p.mu.RLock()
	old, hasOld := p.cfg.Find(draft.ID)
	allowStdio := p.cfg.AllowStdio
	p.mu.RUnlock()
	if draft.Transport == TransportStdio && !allowStdio {
		res.Error = "stdio 型 Server 需要先在外部 MCP 页开启「允许 stdio」"
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	if hasOld {
		// 只有鉴权字段未变时才继承旧密文；切换 bearer/header 或改头名必须重新填值
		if old.SecretField() == draft.SecretField() {
			tokenSealed = old.Token
		}
		if len(draft.SecretHeaders) == 0 {
			draft.SecretHeaders = old.SecretHeaders // 未提交敏感头 → 全量沿用
		} else {
			merged := map[string]string{}
			for k, v := range old.SecretHeaders {
				merged[k] = v // 旧密文原样保留，headersForTest 按 v2: 前缀解密
			}
			for k, v := range draft.SecretHeaders {
				v = strings.TrimSpace(v)
				switch {
				case v == "" || v == "__KEEP__":
					// 留空沿用旧值
				case v == "__DELETE__":
					delete(merged, k)
				default:
					merged[k] = v
				}
			}
			// 用户从清单中删除的行：draft 不含该 key → 删除
			for k := range merged {
				if _, ok := draft.SecretHeaders[k]; !ok {
					delete(merged, k)
				}
			}
			draft.SecretHeaders = merged
		}
		if len(draft.SecretEnv) == 0 {
			draft.SecretEnv = old.SecretEnv // 未提交敏感环境变量 → 全量沿用
		} else {
			merged := map[string]string{}
			for k, v := range old.SecretEnv {
				merged[k] = v
			}
			for k, v := range draft.SecretEnv {
				v = strings.TrimSpace(v)
				switch {
				case v == "" || v == "__KEEP__":
				case v == "__DELETE__":
					delete(merged, k)
				default:
					merged[k] = v
				}
			}
			for k := range merged {
				if _, ok := draft.SecretEnv[k]; !ok {
					delete(merged, k)
				}
			}
			draft.SecretEnv = merged
		}
	}
	if draft.RequiresAuth() && strings.TrimSpace(draft.Token) == "" {
		draft.Token = tokenSealed // 复用旧密文
		tokenIsSealed = draft.Token != ""
	}
	if draft.RequiresAuth() && draft.Token == "" {
		res.Error = "请填写鉴权 Token / 请求头值"
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	env, err := p.envForTest(draft)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	c, err := newClient(draft, env)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	headers, err := p.headersForTest(draft, tokenIsSealed)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	defer c.Close(ctx, headers)
	testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tools, proto, err := c.ListTools(testCtx, headers)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedMs = time.Since(start).Milliseconds()
		return res
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	for _, t := range tools {
		if t.Name == "" {
			continue
		}
		res.Tools = append(res.Tools, ToolOption{
			Name:            t.Name,
			Description:     truncRunes(t.DisplayDesc(), maxDescRunes),
			ReadOnlyHint:    t.Annotations.ReadOnlyHint,
			DestructiveHint: t.Annotations.DestructiveHint,
			Enabled:         effective.ToolEnabled(t.Name),
			ReadOnly:        effective.ReadOnly(t.Name),
		})
	}
	res.OK = true
	res.Protocol = proto
	res.ServerName = draft.Name
	res.ElapsedMs = time.Since(start).Milliseconds()
	return res
}

// SaveConfig 校验、合并密钥、落库并刷新；随后并发同步启用的 Server。
func (p *Provider) SaveConfig(in Config) error {
	normalized, err := p.mergeConfig(in)
	if err != nil {
		return err
	}
	if err := saveConfig(p.db, normalized); err != nil {
		return err
	}
	p.mu.Lock()
	oldCfg := p.cfg
	oldClients := p.clients
	p.cfg = normalized
	p.clients = map[string]rpcClient{}
	p.rebuildLocked()
	p.mu.Unlock()
	p.closeClients(oldClients, oldCfg)
	p.syncEnabled()
	return nil
}

func (p *Provider) closeClients(clients map[string]rpcClient, cfg Config) {
	if len(clients) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for id, c := range clients {
		srv, ok := cfg.Find(id)
		if !ok {
			c.Close(ctx, nil)
			continue
		}
		headers, _ := p.headersFor(srv, true)
		c.Close(ctx, headers)
	}
}

// Delete 删除 Server（配置、快照、会话、映射）。
func (p *Provider) Delete(id string) error {
	p.mu.Lock()
	cfg := p.cfg
	idx := -1
	for i, s := range cfg.Servers {
		if s.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		p.mu.Unlock()
		return fmt.Errorf("Server 不存在: %s", id)
	}
	oldSrv := cfg.Servers[idx]
	cfg.Servers = append(cfg.Servers[:idx], cfg.Servers[idx+1:]...)
	if err := saveConfig(p.db, cfg); err != nil {
		p.mu.Unlock()
		return err
	}
	p.cfg = cfg
	delete(p.cache.Servers, id)
	oldClient := p.clients[id]
	delete(p.clients, id)
	delete(p.runtime, id)
	p.rebuildLocked()
	p.mu.Unlock()
	p.persistCache()
	if oldClient != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		headers, _ := p.headersFor(oldSrv, true)
		oldClient.Close(ctx, headers)
		cancel()
	}
	return nil
}

// CloseAll 面板退出时尽力释放远端会话。
func (p *Provider) CloseAll() {
	// 工具已在内存可见时，启动同步可能仍在写快照；不能在后台任务退出前拆除客户端。
	p.startupMu.Lock()
	if p.startupCancel != nil {
		p.startupCancel()
		p.startupWG.Wait()
		p.startupCancel = nil
	}
	p.startupMu.Unlock()
	p.mu.Lock()
	clients := p.clients
	p.clients = map[string]rpcClient{}
	cfg := p.cfg
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for id, c := range clients {
		srv, ok := cfg.Find(id)
		if !ok {
			continue
		}
		headers, _ := p.headersFor(srv, true)
		c.Close(ctx, headers)
	}
}

// mergeConfig 校验并合并密钥（Token / SecretHeaders 留空表示沿用旧密文）。
func (p *Provider) mergeConfig(in Config) (Config, error) {
	if len(in.Servers) > maxServers {
		return Config{}, fmt.Errorf("Server 数量超过上限（%d）", maxServers)
	}
	p.mu.RLock()
	old := p.cfg
	p.mu.RUnlock()
	out := Config{Version: 1, AllowStdio: in.AllowStdio, Servers: make([]Server, 0, len(in.Servers))}
	seen := map[string]bool{}
	for _, s := range in.Servers {
		s.Normalize()
		if err := s.Validate(); err != nil {
			return Config{}, err
		}
		if s.Transport == TransportStdio && !out.AllowStdio {
			return Config{}, fmt.Errorf("Server %s 为 stdio 型：请先在「外部 MCP」页开启「允许 stdio」（本机命令执行，高风险）", s.ID)
		}
		// PrevID：前端编辑已有 Server 时随行携带，强制 ID 不可变（密文 AAD 与 ID 绑定）
		if s.PrevID != "" {
			if s.PrevID != s.ID {
				return Config{}, fmt.Errorf("Server ID 创建后不可修改（需删除后重建）")
			}
			if _, ok := old.Find(s.PrevID); !ok {
				return Config{}, fmt.Errorf("要编辑的 Server 已不存在: %s", s.PrevID)
			}
		}
		s.PrevID = "" // 不落库
		if seen[s.ID] {
			return Config{}, fmt.Errorf("Server ID 重复: %s", s.ID)
		}
		seen[s.ID] = true
		prev, hasPrev := old.Find(s.ID)

		token := strings.TrimSpace(s.Token)
		switch {
		case !s.RequiresAuth():
			// 无鉴权模式不保存任何密钥（避免空串也被加密落库）
			s.Token = ""
		case token == "__DELETE__":
			s.Token = ""
		case token == "" && hasPrev && prev.Token != "" && prev.SecretField() == s.SecretField():
			// 仅鉴权字段未变且旧值存在时才能沿用旧密文（AAD 与字段名绑定）
			s.Token = prev.Token
		case token == "" && s.RequiresAuth():
			return Config{}, fmt.Errorf("Server %s 需要鉴权，请填写 Token（鉴权方式/头名变更后不能留空沿用）", s.ID)
		default:
			field := s.SecretField()
			sealed, err := p.box.SealECtx(pkg.CtxExtMCPSecret(s.ID, field), token)
			if err != nil {
				return Config{}, err
			}
			s.Token = sealed
		}

		var prevSecret map[string]string
		if hasPrev {
			prevSecret = prev.SecretHeaders
		}
		merged := map[string]string{}
		if len(s.SecretHeaders) == 0 && len(prevSecret) > 0 {
			merged = prevSecret // 未提交敏感头 → 全量沿用以避免误删
		}
		for k, v := range s.SecretHeaders {
			v = strings.TrimSpace(v)
			switch {
			case v == "__DELETE__":
				// 删除
			case v == "" || v == "__KEEP__":
				if oldV, ok := prevSecret[k]; ok && oldV != "" {
					merged[k] = oldV
				}
			default:
				sealed, err := p.box.SealECtx(pkg.CtxExtMCPSecret(s.ID, "header."+k), v)
				if err != nil {
					return Config{}, err
				}
				merged[k] = sealed
			}
		}
		s.SecretHeaders = merged
		var prevSecretEnv map[string]string
		if hasPrev {
			prevSecretEnv = prev.SecretEnv
		}
		mergedEnv := map[string]string{}
		if len(s.SecretEnv) == 0 && len(prevSecretEnv) > 0 {
			mergedEnv = prevSecretEnv // 未提交敏感环境变量 → 全量沿用
		}
		for k, v := range s.SecretEnv {
			v = strings.TrimSpace(v)
			switch {
			case v == "__DELETE__":
			case v == "" || v == "__KEEP__":
				if oldV, ok := prevSecretEnv[k]; ok && oldV != "" {
					mergedEnv[k] = oldV
				}
			default:
				sealed, err := p.box.SealECtx(pkg.CtxExtMCPSecret(s.ID, "env."+k), v)
				if err != nil {
					return Config{}, err
				}
				mergedEnv[k] = sealed
			}
		}
		s.SecretEnv = mergedEnv
		out.Servers = append(out.Servers, s)
	}
	// 兜底防重命名：旧 Server 消失、同时又出现同名同 URL 的新 ID，视为修改 ID。
	// （兼容绕过 PrevID 直接调 API 的情况；同配置删除后立即重建也会被拦，需先删再分两次保存）
	for _, oldSrv := range old.Servers {
		if seen[oldSrv.ID] {
			continue
		}
		for _, newSrv := range out.Servers {
			if newSrv.Name == oldSrv.Name && newSrv.URL == oldSrv.URL {
				return Config{}, fmt.Errorf("检测到 Server %s 被重命名（ID 创建后不可修改，需删除后重建）", oldSrv.ID)
			}
		}
	}
	return out, nil
}

func (p *Provider) syncEnabledIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ids := make([]string, 0, len(p.cfg.Servers))
	for _, s := range p.cfg.Servers {
		if s.Enabled {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

func (p *Provider) syncOne(parent context.Context, id string) {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	if _, err := p.Sync(ctx, id); err != nil && parent.Err() == nil {
		slog.Warn("外部 MCP 同步失败", "server", id, "err", err)
	}
}

// syncEnabled 保存配置后同步所有已启用 Server（调用方等待完成）。
func (p *Provider) syncEnabled() {
	var wg sync.WaitGroup
	for _, id := range p.syncEnabledIDs() {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			p.syncOne(context.Background(), id)
		}(id)
	}
	wg.Wait()
}

// syncEnabledAsync 面板启动后在后台刷新已启用 Server 的工具快照，不阻塞启动。
func (p *Provider) syncEnabledAsync() {
	p.startupMu.Lock()
	defer p.startupMu.Unlock()
	if p.startupCancel != nil {
		p.startupCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.startupCancel = cancel
	for _, id := range p.syncEnabledIDs() {
		p.startupWG.Go(func() { p.syncOne(ctx, id) })
	}
}

// rebuildLocked 由配置 + 快照重建工具表与反向映射。调用方必须持写锁。
func (p *Provider) rebuildLocked() {
	p.tools = nil
	p.mapping = map[string]int{}
	for _, srv := range p.cfg.Servers {
		if !srv.Enabled {
			continue
		}
		entry := p.cache.Servers[srv.ID]
		cands := make([]ToolSpec, 0, len(entry.Tools))
		for _, t := range entry.Tools {
			if t.Name == "" || !srv.ToolEnabled(t.Name) {
				continue
			}
			cands = append(cands, t)
		}
		// 确定性排序：只读优先 → 显式启用 → 其余，同级按远端名升序（稳定 Prompt Cache）
		sort.SliceStable(cands, func(i, j int) bool {
			ri, rj := toolRank(srv, cands[i].Name), toolRank(srv, cands[j].Name)
			if ri != rj {
				return ri < rj
			}
			return cands[i].Name < cands[j].Name
		})
		for _, t := range cands {
			exposed := ExposedName(srv.ID, t.Name)
			if _, dup := p.mapping[exposed]; dup {
				slog.Warn("外部 MCP 工具名冲突，已跳过", "server", srv.ID, "tool", t.Name, "exposed", exposed)
				continue
			}
			readOnly := srv.ReadOnly(t.Name)
			p.mapping[exposed] = len(p.tools)
			p.tools = append(p.tools, Tool{
				Name:                exposed,
				Remote:              t.Name,
				ServerID:            srv.ID,
				ServerName:          srv.Name,
				Desc:                fmt.Sprintf("外部MCP[%s] %s", srv.Name, truncRunes(t.DisplayDesc(), maxDescRunes)),
				Schema:              normalizeSchema(t.InputSchema),
				Mutating:            !readOnly,
				ReadOnly:            readOnly,
				AllowBackgroundAuto: srv.AllowBackgroundAuto,
			})
		}
	}
}

func toolRank(srv Server, name string) int {
	if srv.ReadOnly(name) {
		return 0
	}
	for _, t := range srv.EnabledTools {
		if t == name {
			return 1
		}
	}
	return 2
}

// NormalizeSchema 第三方 inputSchema 常见缺 type/properties，补齐以兼容模型网关。
// 导出给「插件继承 MCP」复用同一套归一化规则。
func NormalizeSchema(in map[string]any) map[string]any { return normalizeSchema(in) }

// normalizeSchema 第三方 inputSchema 常见缺 type/properties，补齐以兼容模型网关。
func normalizeSchema(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	if _, ok := out["properties"]; !ok {
		out["properties"] = map[string]any{}
	}
	return out
}

func truncRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// clientFor 取或建该 Server 的客户端。
func (p *Provider) clientFor(id string) (Server, rpcClient, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	srv, ok := p.cfg.Find(id)
	if !ok {
		return Server{}, nil, fmt.Errorf("Server 不存在: %s", id)
	}
	if c, ok := p.clients[id]; ok {
		return srv, c, nil
	}
	var env map[string]string
	var err error
	if srv.Transport == TransportStdio {
		if !p.cfg.AllowStdio {
			return srv, nil, fmt.Errorf("stdio 型 Server 未启用：请先在外部 MCP 页开启「允许 stdio」")
		}
		env, err = p.envFor(srv, true)
		if err != nil {
			return srv, nil, err
		}
	}
	c, err := newClient(srv, env)
	if err != nil {
		return srv, nil, err
	}
	p.clients[id] = c
	return srv, c, nil
}

// envFor 组装 stdio 子进程环境变量（普通值 + 解密后的敏感值）。
func (p *Provider) envFor(srv Server, sealed bool) (map[string]string, error) {
	out := cloneMap(srv.Env)
	if !sealed {
		for k, v := range srv.SecretEnv {
			out[k] = v
		}
		return out, nil
	}
	for k, v := range srv.SecretEnv {
		if strings.TrimSpace(k) == "" || v == "" {
			continue
		}
		dec, err := p.box.OpenCtx(pkg.CtxExtMCPSecret(srv.ID, "env."+k), v)
		if err != nil {
			return nil, fmt.Errorf("解密敏感环境变量 %s 失败: %w", k, err)
		}
		out[k] = dec
	}
	return out, nil
}

// envForTest 草稿环境变量：已是 v2: 密文的值解密，其余按明文使用。
func (p *Provider) envForTest(srv Server) (map[string]string, error) {
	out := cloneMap(srv.Env)
	for k, v := range srv.SecretEnv {
		if strings.TrimSpace(k) == "" || v == "" {
			continue
		}
		if strings.HasPrefix(v, "v2:") {
			dec, err := p.box.OpenCtx(pkg.CtxExtMCPSecret(srv.ID, "env."+k), v)
			if err != nil {
				return nil, fmt.Errorf("解密敏感环境变量 %s 失败: %w", k, err)
			}
			out[k] = dec
			continue
		}
		out[k] = v
	}
	return out, nil
}

// PlainHeaders 组装明文 Server 的鉴权与附加请求头（Token/SecretHeaders 均为明文）。
// 供「插件继承 MCP」在内存中使用，不经过 SecretBox；配置须先通过 Server.Validate。
func PlainHeaders(srv Server) map[string]string {
	out := map[string]string{}
	for k, v := range srv.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	if srv.RequiresAuth() && srv.Token != "" {
		if srv.AuthMode == AuthHeader {
			out[strings.TrimSpace(srv.AuthHeader)] = srv.Token
		} else {
			out["Authorization"] = "Bearer " + srv.Token
		}
	}
	for k, v := range srv.SecretHeaders {
		if strings.TrimSpace(k) != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

// headersFor 组装鉴权与附加请求头。sealed=true 时 srv.Token/SecretHeaders 为密文。
func (p *Provider) headersFor(srv Server, sealed bool) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range srv.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	if srv.RequiresAuth() && srv.Token != "" {
		plain := srv.Token
		if sealed {
			dec, err := p.box.OpenCtx(pkg.CtxExtMCPSecret(srv.ID, srv.SecretField()), srv.Token)
			if err != nil {
				return nil, fmt.Errorf("解密鉴权 Token 失败（Server ID 是否被修改？）: %w", err)
			}
			plain = dec
		}
		if srv.AuthMode == AuthHeader {
			out[strings.TrimSpace(srv.AuthHeader)] = plain
		} else {
			out["Authorization"] = "Bearer " + plain
		}
	}
	for k, v := range srv.SecretHeaders {
		if strings.TrimSpace(k) == "" || v == "" {
			continue
		}
		if sealed {
			dec, err := p.box.OpenCtx(pkg.CtxExtMCPSecret(srv.ID, "header."+k), v)
			if err != nil {
				return nil, fmt.Errorf("解密敏感请求头 %s 失败: %w", k, err)
			}
			out[k] = dec
		} else {
			out[k] = v
		}
	}
	return out, nil
}

func (p *Provider) headersForTest(srv Server, tokenSealed bool) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range srv.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	if srv.RequiresAuth() && srv.Token != "" {
		plain := srv.Token
		if tokenSealed {
			dec, err := p.box.OpenCtx(pkg.CtxExtMCPSecret(srv.ID, srv.SecretField()), srv.Token)
			if err != nil {
				return nil, fmt.Errorf("解密鉴权 Token 失败: %w", err)
			}
			plain = dec
		}
		if srv.AuthMode == AuthHeader {
			out[strings.TrimSpace(srv.AuthHeader)] = plain
		} else {
			out["Authorization"] = "Bearer " + plain
		}
	}
	for k, v := range srv.SecretHeaders {
		if strings.TrimSpace(k) == "" || v == "" {
			continue
		}
		if strings.HasPrefix(v, "v2:") {
			dec, err := p.box.OpenCtx(pkg.CtxExtMCPSecret(srv.ID, "header."+k), v)
			if err != nil {
				return nil, fmt.Errorf("解密敏感请求头 %s 失败: %w", k, err)
			}
			out[k] = dec
		} else {
			out[k] = v
		}
	}
	return out, nil
}

func (p *Provider) circuitGuard(id string) error {
	p.mu.RLock()
	rt := p.runtime[id]
	p.mu.RUnlock()
	if rt != nil && time.Now().Before(rt.openUntil) {
		return fmt.Errorf("外部 MCP 服务暂不可用（熔断冷却中，剩余 %d 秒）", int(time.Until(rt.openUntil).Seconds())+1)
	}
	return nil
}
func (p *Provider) markFailure(id string, err error) {
	if err == nil || !errors.Is(err, ErrTransport) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	rt := p.runtime[id]
	if rt == nil {
		rt = &runtimeState{}
		p.runtime[id] = rt
	}
	rt.failures++
	rt.lastCallErr = err.Error()
	if rt.failures >= circuitThreshold {
		rt.openUntil = time.Now().Add(circuitCooldown)
		rt.failures = 0
		slog.Warn("外部 MCP 连续失败，进入熔断冷却", "server", id, "err", err)
	}
}

func (p *Provider) markSuccess(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if rt := p.runtime[id]; rt != nil {
		rt.failures = 0
		rt.openUntil = time.Time{}
		rt.lastCallErr = ""
	}
}

func (p *Provider) recordSyncError(id string, err error) {
	p.mu.Lock()
	entry := p.cache.Servers[id]
	entry.Error = err.Error()
	p.cache.Servers[id] = entry
	p.mu.Unlock()
	p.persistCache()
}

func (p *Provider) loadCache() Cache {
	c := Cache{Version: 1, Servers: map[string]CacheEntry{}}
	if p.cachePath == "" {
		return c
	}
	data, err := os.ReadFile(p.cachePath)
	if err != nil {
		return c
	}
	if json.Unmarshal(data, &c) != nil || c.Servers == nil {
		slog.Warn("外部 MCP 工具快照损坏，已按空缓存处理", "path", p.cachePath)
		return Cache{Version: 1, Servers: map[string]CacheEntry{}}
	}
	return c
}

func (p *Provider) persistCache() {
	if p.cachePath == "" {
		return
	}
	p.cachePersistMu.Lock()
	defer p.cachePersistMu.Unlock()
	p.mu.RLock()
	data, err := json.MarshalIndent(p.cache, "", "  ")
	p.mu.RUnlock()
	if err != nil {
		return
	}
	tmp := p.cachePath + ".tmp"
	if err := os.MkdirAll(filepath.Dir(p.cachePath), 0o755); err != nil {
		return
	}
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		slog.Warn("写入外部 MCP 工具快照失败", "err", err)
		return
	}
	_ = os.Rename(tmp, p.cachePath)
}
