// Package browser 浏览器扩展桥：Chrome/Edge MV3 扩展出站连接面板，把真实标签页
// 暴露给 MCP 工具与面板「浏览器」页。
//
// 设计要点：
//   - 扩展出站连面板（首帧 hello 带配对 token），面板不开放任何入站控制端口；
//   - 可见性事实在扩展侧：人工打开/新增的标签页默认对 Agent 不可见，人工可在面板改；
//     面板对 MCP 再做一次校验，隐藏标签即使被猜到 ID 也不能操作；
//   - 页面操作走 Chrome DevTools Protocol（chrome.debugger），截图只回传 JPEG 预览；
//   - Agent 每次操作都有内存态活动记录，经 WS topic browser 实时推送到「浏览器」页。
package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"gorm.io/gorm"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

const (
	// SourceAgent MCP / 内置 Agent 发起的操作。
	SourceAgent = "agent"
	// SourceHuman 面板「浏览器」页人工发起的操作。
	SourceHuman = "human"

	// wsTopic 浏览器页订阅的 WS 主题。
	wsTopic = "browser"

	maxTabsPerProfile = 500
	maxActivity       = 120
	maxPreviewBytes   = 4 << 20
	maxPreviewTabs    = 24
)

// ErrOffline 浏览器扩展当前不在线。
var ErrOffline = errors.New("浏览器扩展未连接：请先在「浏览器」页完成扩展安装与配对")

// ErrHiddenTab 标签页没有对 Agent 开放。
var ErrHiddenTab = errors.New("该标签页未对 Agent 可见，需由人工在面板「浏览器」页开启可见性")

// Tab 面板侧的标签页快照。ID 为跨扩展唯一的公开 ID（p<profileId>_<nativeTabId>）。
type Tab struct {
	ID           string
	ProfileID    uint
	NativeID     int
	WindowID     int
	Index        int
	Title        string
	URL          string
	FavIconURL   string
	Active       bool
	Status       string
	Owner        string // agent | human
	AgentVisible bool
	UpdatedAt    time.Time
	PreviewSeq   int64
}

// TabView 对外（HTTP / MCP / WS）的标签页视图。
type TabView struct {
	ID           string    `json:"id"`
	ProfileID    uint      `json:"profileId"`
	Title        string    `json:"title"`
	URL          string    `json:"url"`
	FavIconURL   string    `json:"favIconUrl"`
	Active       bool      `json:"active"`
	Status       string    `json:"status"`
	Owner        string    `json:"owner"`
	AgentVisible bool      `json:"agentVisible"`
	WindowID     int       `json:"windowId"`
	Index        int       `json:"index"`
	UpdatedAt    time.Time `json:"updatedAt"`
	PreviewSeq   int64     `json:"previewSeq"`
	Notice       string    `json:"notice,omitempty"`
}

// ProfileView 浏览器扩展配对记录 + 在线态。
type ProfileView struct {
	ID              uint       `json:"id"`
	Name            string     `json:"name"`
	Online          bool       `json:"online"`
	Version         string     `json:"version"`
	Browser         string     `json:"browser"`
	UserAgent       string     `json:"userAgent"`
	CreatedAt       time.Time  `json:"createdAt"`
	LastSeen        *time.Time `json:"lastSeen"`
	ConnectedAt     *time.Time `json:"connectedAt"`
	TabCount        int        `json:"tabCount"`
	VisibleTabCount int        `json:"visibleTabCount"`
}

// Activity 一次 Agent/人工浏览器操作，实时推送到「浏览器」页。
type Activity struct {
	ID         string     `json:"id"`
	ProfileID  uint       `json:"profileId"`
	TabID      string     `json:"tabId,omitempty"`
	TabTitle   string     `json:"tabTitle,omitempty"`
	TabURL     string     `json:"tabUrl,omitempty"`
	Tool       string     `json:"tool"`
	Action     string     `json:"action"`
	Summary    string     `json:"summary"`
	Source     string     `json:"source"` // agent | human
	Status     string     `json:"status"` // running | ok | error
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	DurationMs int64      `json:"durationMs"`
	Error      string     `json:"error,omitempty"`
}

// State 浏览器页初始/重连快照。
type State struct {
	Profiles   []ProfileView `json:"profiles"`
	Tabs       []TabView     `json:"tabs"`
	Activities []Activity    `json:"activities"`
}

// Screenshot 一张页面截图（同时用于 MCP image 内容块与页面预览缓存）。
type Screenshot struct {
	Tab  TabView
	Data []byte
	Mime string
	Seq  int64
}

type previewEntry struct {
	data []byte
	mime string
	seq  int64
	at   time.Time
}

type extConn struct {
	profileID uint
	c         *websocket.Conn
	started   time.Time
	version   string
	browser   string
	ua        string

	writeMu  sync.Mutex
	pendMu   sync.Mutex
	pending  map[string]chan extReply
	lastSeen atomic.Int64
	done     chan struct{}
	once     sync.Once
}

type extReply struct {
	Type   string         `json:"type"`
	ID     string         `json:"id"`
	OK     bool           `json:"ok"`
	Result map[string]any `json:"result"`
	Error  string         `json:"error"`
}

type rawTab struct {
	TabID        int    `json:"tabId"`
	WindowID     int    `json:"windowId"`
	Index        int    `json:"index"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	FavIconURL   string `json:"favIconUrl"`
	Active       bool   `json:"active"`
	Status       string `json:"status"`
	Owner        string `json:"owner"`
	AgentVisible bool   `json:"agentVisible"`
}

// Service 浏览器桥控制面。
type Service struct {
	db  *gorm.DB
	hub *ws.Hub

	mu          sync.Mutex
	conns       map[uint]*extConn
	tabs        map[string]*Tab
	previews    map[string]*previewEntry
	activities  []*Activity
	lastProfile uint
}

func New(db *gorm.DB, hub *ws.Hub) *Service {
	return &Service{
		db:       db,
		hub:      hub,
		conns:    map[uint]*extConn{},
		tabs:     map[string]*Tab{},
		previews: map[string]*previewEntry{},
	}
}

func hashToken(tok string) string { return pkg.SHA256Hex(tok) }

func tabID(profileID uint, nativeID int) string {
	return fmt.Sprintf("p%d_%d", profileID, nativeID)
}

// parseTabID 解析公开 ID；numeric 兼容只传原生数字 tabId 的调用方（使用默认 Profile）。
func parseTabID(ref string) (profileID uint, nativeID int, ok bool) {
	if _, err := fmt.Sscanf(ref, "p%d_%d", &profileID, &nativeID); err == nil && profileID > 0 && nativeID > 0 {
		return profileID, nativeID, true
	}
	return 0, 0, false
}

// Pair 生成一个浏览器扩展配对 token（明文只返回一次）。
func (s *Service) Pair(name string) (model.BrowserProfile, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "我的浏览器"
	}
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}
	tok := "zbp_" + pkg.RandomHex(24)
	rec := model.BrowserProfile{
		Name:      name,
		TokenHash: hashToken(tok),
		CreatedAt: pkg.Now(),
	}
	if err := s.db.Create(&rec).Error; err != nil {
		return model.BrowserProfile{}, "", err
	}
	return rec, tok, nil
}

// RotateToken 轮换配对 token：旧 token 立即失效，在线连接被断开等待重新配对。
func (s *Service) RotateToken(id uint) (string, error) {
	tok := "zbp_" + pkg.RandomHex(24)
	res := s.db.Model(&model.BrowserProfile{}).Where("id = ?", id).Update("token_hash", hashToken(tok))
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 {
		return "", fmt.Errorf("配对记录不存在")
	}
	s.disconnect(id, 4001, "token rotated")
	s.broadcastState()
	return tok, nil
}

// RemoveProfile 撤销配对并断开在线连接。
func (s *Service) RemoveProfile(id uint) error {
	if err := s.db.Delete(&model.BrowserProfile{}, id).Error; err != nil {
		return err
	}
	s.disconnect(id, 4001, "profile removed")
	s.mu.Lock()
	for k, t := range s.tabs {
		if t.ProfileID == id {
			delete(s.tabs, k)
			delete(s.previews, k)
		}
	}
	if s.lastProfile == id {
		s.lastProfile = 0
	}
	s.mu.Unlock()
	s.broadcastState()
	return nil
}

func (s *Service) disconnect(id uint, code websocket.StatusCode, reason string) {
	s.mu.Lock()
	c := s.conns[id]
	delete(s.conns, id)
	s.mu.Unlock()
	if c != nil {
		c.close(code, reason)
	}
}

// State 返回「浏览器」页需要的全量状态。
func (s *Service) State() State {
	var profiles []model.BrowserProfile
	_ = s.db.Order("id").Find(&profiles).Error
	s.mu.Lock()
	views := make([]ProfileView, 0, len(profiles))
	for _, p := range profiles {
		v := ProfileView{ID: p.ID, Name: p.Name, Version: p.Version, Browser: p.Browser,
			UserAgent: p.UserAgent, CreatedAt: p.CreatedAt, LastSeen: p.LastSeen}
		if c := s.conns[p.ID]; c != nil {
			v.Online = true
			st := c.started
			v.ConnectedAt = &st
			if c.version != "" {
				v.Version = c.version
			}
			if c.browser != "" {
				v.Browser = c.browser
			}
			if c.ua != "" {
				v.UserAgent = c.ua
			}
			if ns := c.lastSeen.Load(); ns > 0 {
				t := time.Unix(0, ns)
				v.LastSeen = &t
			}
		}
		for _, t := range s.tabs {
			if t.ProfileID != p.ID {
				continue
			}
			v.TabCount++
			if t.AgentVisible {
				v.VisibleTabCount++
			}
		}
		views = append(views, v)
	}
	tabs := make([]TabView, 0, len(s.tabs))
	for _, t := range s.tabs {
		tabs = append(tabs, t.view())
	}
	sort.Slice(tabs, func(i, j int) bool {
		if tabs[i].ProfileID != tabs[j].ProfileID {
			return tabs[i].ProfileID < tabs[j].ProfileID
		}
		if tabs[i].WindowID != tabs[j].WindowID {
			return tabs[i].WindowID < tabs[j].WindowID
		}
		return tabs[i].Index < tabs[j].Index
	})
	acts := make([]Activity, 0, len(s.activities))
	for i := len(s.activities) - 1; i >= 0; i-- {
		acts = append(acts, *s.activities[i])
	}
	s.mu.Unlock()
	sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
	return State{Profiles: views, Tabs: tabs, Activities: acts}
}

// Preview 返回标签页最近一次截图缓存。
func (s *Service) Preview(tabRef string) ([]byte, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.previews[tabRef]
	if p == nil {
		return nil, "", false
	}
	out := make([]byte, len(p.data))
	copy(out, p.data)
	return out, p.mime, true
}

func (t *Tab) view() TabView {
	return TabView{
		ID: t.ID, ProfileID: t.ProfileID, Title: t.Title, URL: t.URL, FavIconURL: t.FavIconURL,
		Active: t.Active, Status: t.Status, Owner: t.Owner, AgentVisible: t.AgentVisible,
		WindowID: t.WindowID, Index: t.Index, UpdatedAt: t.UpdatedAt, PreviewSeq: t.PreviewSeq,
	}
}

// ---------------- 扩展连接 ----------------

type extHello struct {
	Type    string `json:"type"`
	Token   string `json:"token"`
	Name    string `json:"name"`
	Browser string `json:"browser"`
	Version string `json:"version"`
}

// ServeExtension 接收一条扩展长连接：首帧 hello 携带配对 token。
func (s *Service) ServeExtension(c *websocket.Conn, clientIP, userAgent, panelOrigin string) {
	c.SetReadLimit(16 << 20)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	mt, data, err := c.Read(ctx)
	cancel()
	if err != nil || mt != websocket.MessageText {
		_ = c.Close(websocket.StatusPolicyViolation, "no hello")
		return
	}
	var hello extHello
	if json.Unmarshal(data, &hello) != nil || hello.Type != "hello" || strings.TrimSpace(hello.Token) == "" {
		_ = c.Close(websocket.StatusPolicyViolation, "bad hello")
		return
	}
	var profile model.BrowserProfile
	if err := s.db.Where("token_hash = ?", hashToken(strings.TrimSpace(hello.Token))).First(&profile).Error; err != nil {
		_ = c.Close(4001, "invalid token")
		return
	}
	if hello.Browser == "" {
		hello.Browser = browserFromUA(userAgent)
	}
	now := pkg.Now()
	_ = s.db.Model(&model.BrowserProfile{}).Where("id = ?", profile.ID).Updates(map[string]any{
		"version":    hello.Version,
		"browser":    hello.Browser,
		"user_agent": userAgent,
		"last_seen":  &now,
	}).Error

	ec := &extConn{
		profileID: profile.ID, c: c, started: now,
		version: hello.Version, browser: hello.Browser, ua: userAgent,
		pending: map[string]chan extReply{}, done: make(chan struct{}),
	}
	ec.lastSeen.Store(now.UnixNano())

	s.mu.Lock()
	old := s.conns[profile.ID]
	s.conns[profile.ID] = ec
	s.lastProfile = profile.ID
	s.mu.Unlock()
	if old != nil {
		old.close(4002, "replaced by new connection")
	}
	slog.Info("浏览器扩展已连接", "profile", profile.ID, "browser", hello.Browser, "ip", clientIP, "version", hello.Version)

	_ = ec.send(map[string]any{
		"type":         "welcome",
		"profileId":    profile.ID,
		"heartbeatSec": 20,
		"panelVersion": buildinfo.Version,
		"panelOrigin":  panelOrigin,
	})
	s.broadcastState()

	defer func() {
		ec.close(websocket.StatusNormalClosure, "")
		removed := false
		s.mu.Lock()
		if cur, ok := s.conns[profile.ID]; ok && cur == ec {
			delete(s.conns, profile.ID)
			removed = true
		}
		s.mu.Unlock()
		if removed {
			seen := pkg.Now()
			_ = s.db.Model(&model.BrowserProfile{}).Where("id = ?", profile.ID).Update("last_seen", &seen).Error
			slog.Info("浏览器扩展已断开", "profile", profile.ID)
			s.broadcastState()
		}
	}()

	go ec.pingLoop()
	for {
		rctx, rcancel := context.WithTimeout(context.Background(), 75*time.Second)
		mt, data, err := c.Read(rctx)
		rcancel()
		if err != nil {
			return
		}
		if mt != websocket.MessageText {
			continue
		}
		// 被替换/撤销的旧连接可能还会读到最后几帧：不再让它改标签页状态。
		s.mu.Lock()
		current := s.conns[profile.ID] == ec
		s.mu.Unlock()
		if !current {
			return
		}
		ec.lastSeen.Store(time.Now().UnixNano())
		var msg map[string]json.RawMessage
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		typ := rawString(msg["type"])
		switch typ {
		case "pong", "heartbeat":
			// 心跳只用于 liveness，不写库。
		case "cmdResult":
			var r extReply
			if json.Unmarshal(data, &r) != nil {
				continue
			}
			ec.resolve(r)
		case "event":
			s.onExtensionEvent(profile.ID, msg)
		}
	}
}

func browserFromUA(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	// 只取产品标识前的浏览器/系统线索，避免把完整 UA 塞进 UI。
	name := "Chrome/Edge"
	switch {
	case strings.Contains(ua, "Edg/"):
		name = "Microsoft Edge"
	case strings.Contains(ua, "Chrome/"):
		name = "Google Chrome"
	case strings.Contains(ua, "Firefox/"):
		name = "Firefox"
	}
	osName := ""
	switch {
	case strings.Contains(ua, "Windows"):
		osName = "Windows"
	case strings.Contains(ua, "Macintosh"), strings.Contains(ua, "Mac OS X"):
		osName = "macOS"
	case strings.Contains(ua, "Linux"):
		osName = "Linux"
	}
	if osName != "" {
		return name + " · " + osName
	}
	return name
}

func rawString(v json.RawMessage) string {
	var s string
	_ = json.Unmarshal(v, &s)
	return s
}

func (c *extConn) close(code websocket.StatusCode, reason string) {
	c.once.Do(func() {
		close(c.done)
		_ = c.c.Close(code, reason)
	})
}

func (c *extConn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.c.Write(ctx, websocket.MessageText, b)
}

func (c *extConn) resolve(r extReply) {
	c.pendMu.Lock()
	ch := c.pending[r.ID]
	delete(c.pending, r.ID)
	c.pendMu.Unlock()
	if ch != nil {
		ch <- r
	}
}

func (c *extConn) pingLoop() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
			if err := c.send(map[string]any{"type": "tick", "ts": time.Now().Unix()}); err != nil {
				c.close(websocket.StatusGoingAway, "tick failed")
				return
			}
		}
	}
}

// call 发一条扩展指令并等待结果。
func (c *extConn) call(method string, params map[string]any, timeout time.Duration) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	id := "cmd_" + pkg.RandomHex(8)
	ch := make(chan extReply, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()
	defer func() {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
	}()
	if err := c.send(map[string]any{"type": "cmd", "id": id, "method": method, "params": params}); err != nil {
		return nil, fmt.Errorf("浏览器扩展写入失败: %w", err)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if !r.OK {
			if strings.TrimSpace(r.Error) == "" {
				r.Error = "扩展执行失败"
			}
			return nil, fmt.Errorf("%s", r.Error)
		}
		if r.Result == nil {
			return map[string]any{}, nil
		}
		return r.Result, nil
	case <-timer.C:
		return nil, fmt.Errorf("浏览器扩展响应超时（%s）", method)
	case <-c.done:
		return nil, ErrOffline
	}
}

func (s *Service) callExt(profileID uint, method string, params map[string]any, timeout time.Duration) (map[string]any, error) {
	s.mu.Lock()
	c := s.conns[profileID]
	s.mu.Unlock()
	if c == nil {
		return nil, ErrOffline
	}
	return c.call(method, params, timeout)
}

// pickProfile 选择默认 Profile：显式 > 最近操作 > 最近连接。
func (s *Service) pickProfile(profileID uint) (uint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if profileID > 0 {
		if s.conns[profileID] == nil {
			return 0, ErrOffline
		}
		return profileID, nil
	}
	if s.lastProfile > 0 && s.conns[s.lastProfile] != nil {
		return s.lastProfile, nil
	}
	var best uint
	var bestAt time.Time
	for id, c := range s.conns {
		if best == 0 || c.started.After(bestAt) {
			best, bestAt = id, c.started
		}
	}
	if best == 0 {
		return 0, ErrOffline
	}
	s.lastProfile = best
	return best, nil
}

// ---------------- 扩展事件 ----------------

func (s *Service) onExtensionEvent(profileID uint, msg map[string]json.RawMessage) {
	name := rawString(msg["event"])
	switch name {
	case "tabs":
		var payload struct {
			Tabs []rawTab `json:"tabs"`
		}
		if json.Unmarshal(msg["data"], &payload) != nil {
			return
		}
		s.syncTabs(profileID, payload.Tabs)
	case "preview":
		var payload struct {
			TabID int    `json:"tabId"`
			Data  string `json:"data"`
			Mime  string `json:"mimeType"`
		}
		if json.Unmarshal(msg["data"], &payload) != nil || payload.Data == "" {
			return
		}
		s.onPreview(profileID, payload.TabID, payload.Data, payload.Mime)
	case "log":
		var payload struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(msg["data"], &payload) == nil {
			slog.Debug("浏览器扩展日志", "profile", profileID, "msg", payload.Message)
		}
	}
}

func sanitizeText(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

func (s *Service) syncTabs(profileID uint, raw []rawTab) {
	if len(raw) > maxTabsPerProfile {
		raw = raw[:maxTabsPerProfile]
	}
	now := time.Now()
	seen := make(map[string]bool, len(raw))
	s.mu.Lock()
	for _, r := range raw {
		if r.TabID <= 0 {
			continue
		}
		id := tabID(profileID, r.TabID)
		seen[id] = true
		owner := strings.TrimSpace(r.Owner)
		if owner != SourceAgent {
			owner = SourceHuman
		}
		t := s.tabs[id]
		if t == nil {
			t = &Tab{ID: id, ProfileID: profileID, NativeID: r.TabID}
			s.tabs[id] = t
		}
		t.WindowID = r.WindowID
		t.Index = r.Index
		t.Title = sanitizeText(r.Title, 512)
		t.URL = sanitizeText(r.URL, 2048)
		t.FavIconURL = sanitizeText(r.FavIconURL, 2048)
		t.Active = r.Active
		t.Status = sanitizeText(r.Status, 32)
		t.Owner = owner
		t.AgentVisible = r.AgentVisible
		t.UpdatedAt = now
		if r.Active {
			s.lastProfile = profileID
		}
	}
	for id, t := range s.tabs {
		if t.ProfileID == profileID && !seen[id] {
			delete(s.tabs, id)
			delete(s.previews, id)
		}
	}
	s.mu.Unlock()
	s.broadcastState()
}

func (s *Service) onPreview(profileID uint, nativeID int, data, mime string) {
	if strings.TrimSpace(mime) == "" {
		mime = "image/jpeg"
	}
	bin, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(bin) == 0 || len(bin) > maxPreviewBytes {
		return
	}
	id := tabID(profileID, nativeID)
	s.mu.Lock()
	if s.tabs[id] == nil {
		s.mu.Unlock()
		return
	}
	p := s.previews[id]
	if p == nil {
		p = &previewEntry{}
		s.previews[id] = p
	}
	p.data = bin
	p.mime = mime
	p.seq++
	p.at = time.Now()
	seq := p.seq
	s.tabs[id].PreviewSeq = seq
	s.trimPreviewsLocked()
	s.mu.Unlock()
	s.broadcast(map[string]any{
		"type": "preview", "tabId": id, "seq": seq, "at": time.Now(),
	})
}

// trimPreviewsLocked 限制预览缓存标签数，按最近一次截图时间淘汰最旧条目。
func (s *Service) trimPreviewsLocked() {
	if len(s.previews) <= maxPreviewTabs {
		return
	}
	type item struct {
		id string
		at time.Time
	}
	items := make([]item, 0, len(s.previews))
	for id, p := range s.previews {
		items = append(items, item{id: id, at: p.at})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	for i := 0; i < len(items)-maxPreviewTabs; i++ {
		id := items[i].id
		delete(s.previews, id)
		if t := s.tabs[id]; t != nil {
			t.PreviewSeq = 0
		}
	}
}

func (s *Service) storePreview(tabID string, bin []byte, mime string) int64 {
	if strings.TrimSpace(mime) == "" {
		mime = "image/jpeg"
	}
	if len(bin) == 0 || len(bin) > maxPreviewBytes {
		return 0
	}
	s.mu.Lock()
	p := s.previews[tabID]
	if p == nil {
		p = &previewEntry{}
		s.previews[tabID] = p
	}
	p.data = bin
	p.mime = mime
	p.seq++
	p.at = time.Now()
	seq := p.seq
	if t := s.tabs[tabID]; t != nil {
		t.PreviewSeq = seq
	}
	s.trimPreviewsLocked()
	s.mu.Unlock()
	s.broadcast(map[string]any{
		"type": "preview", "tabId": tabID, "seq": seq, "at": time.Now(),
	})
	return seq
}

// ---------------- 活动记录与广播 ----------------

func (s *Service) beginActivity(source, tool, action string, t *Tab, summary string) Activity {
	a := &Activity{
		ID: pkg.RandomHex(8), Tool: tool, Action: action, Summary: summary,
		Source: source, Status: "running", StartedAt: time.Now(),
	}
	if t != nil {
		a.ProfileID = t.ProfileID
		a.TabID = t.ID
		a.TabTitle = t.Title
		a.TabURL = t.URL
	}
	s.mu.Lock()
	if t != nil {
		s.lastProfile = t.ProfileID
	}
	s.activities = append(s.activities, a)
	if len(s.activities) > maxActivity {
		s.activities = s.activities[len(s.activities)-maxActivity:]
	}
	out := *a
	s.mu.Unlock()
	s.broadcast(map[string]any{"type": "activity", "activity": out})
	return out
}

func (s *Service) finishActivity(id string, err error) {
	now := time.Now()
	s.mu.Lock()
	var out *Activity
	for i := len(s.activities) - 1; i >= 0; i-- {
		if s.activities[i].ID != id {
			continue
		}
		a := s.activities[i]
		a.FinishedAt = &now
		a.DurationMs = now.Sub(a.StartedAt).Milliseconds()
		if err != nil {
			a.Status = "error"
			a.Error = sanitizeText(err.Error(), 500)
		} else {
			a.Status = "ok"
		}
		cp := *a
		out = &cp
		break
	}
	s.mu.Unlock()
	if out != nil {
		s.broadcast(map[string]any{"type": "activity", "activity": *out})
	}
}

func (s *Service) broadcast(v any) {
	if s.hub == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.hub.Broadcast(wsTopic, b)
}

func (s *Service) broadcastState() {
	s.broadcast(map[string]any{"type": "state", "state": s.State()})
}
