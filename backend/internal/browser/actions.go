package browser

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (s *Service) tabViewByRef(ref string) (TabView, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tabs[ref]; t != nil {
		return t.view(), true
	}
	return TabView{}, false
}

// requireTab 解析标签页引用并做可见性校验。needVisible=true 时隐藏标签一律拒绝。
func (s *Service) requireTab(ref string, profileID uint, needVisible bool) (Tab, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Tab{}, fmt.Errorf("缺少 tabId（先用 action=tabs 获取对 Agent 可见的标签页）")
	}
	pid, nid, ok := parseTabID(ref)
	if !ok {
		n, err := strconv.Atoi(ref)
		if err != nil || n <= 0 {
			return Tab{}, fmt.Errorf("非法 tabId: %s", ref)
		}
		p, err := s.pickProfile(profileID)
		if err != nil {
			return Tab{}, err
		}
		pid, nid = p, n
	}
	if profileID > 0 && pid != profileID {
		return Tab{}, fmt.Errorf("tabId 与 profileId 不匹配")
	}
	id := tabID(pid, nid)
	s.mu.Lock()
	t := s.tabs[id]
	if t == nil {
		s.mu.Unlock()
		return Tab{}, fmt.Errorf("标签页不存在或已关闭: %s", id)
	}
	cp := *t
	if cp.AgentVisible {
		s.lastProfile = cp.ProfileID
	}
	online := s.conns[cp.ProfileID] != nil
	s.mu.Unlock()
	if !online {
		return Tab{}, ErrOffline
	}
	if needVisible && !cp.AgentVisible {
		return Tab{}, ErrHiddenTab
	}
	return cp, nil
}

func isAutomationURL(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func validAutomationURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("URL 无效")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("只允许 http/https URL")
	}
	return nil
}

func shortURL(u string) string {
	u = strings.TrimSpace(u)
	r := []rune(u)
	if len(r) > 140 {
		return string(r[:140]) + "…"
	}
	return u
}

func decodeRawTab(v any) (rawTab, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return rawTab{}, false
	}
	var r rawTab
	if json.Unmarshal(b, &r) != nil || r.TabID <= 0 {
		return rawTab{}, false
	}
	return r, true
}

// upsertTab 把扩展返回的最新标签页写进缓存并返回视图。
func (s *Service) upsertTab(profileID uint, r rawTab) TabView {
	now := time.Now()
	owner := strings.TrimSpace(r.Owner)
	if owner != SourceAgent {
		owner = SourceHuman
	}
	id := tabID(profileID, r.TabID)
	s.mu.Lock()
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
	v := t.view()
	s.mu.Unlock()
	s.broadcastState()
	return v
}

func (s *Service) removeTab(profileID uint, nativeID int) {
	id := tabID(profileID, nativeID)
	s.mu.Lock()
	delete(s.tabs, id)
	delete(s.previews, id)
	s.mu.Unlock()
	s.broadcastState()
}

// OpenTab 打开新标签页。source=agent 强制 owner=agent、visible=true。
func (s *Service) OpenTab(profileID uint, rawURL, owner string, visible, active bool, source string) (TabView, error) {
	if err := validAutomationURL(rawURL); err != nil {
		return TabView{}, err
	}
	pid, err := s.pickProfile(profileID)
	if err != nil {
		return TabView{}, err
	}
	if source == SourceAgent {
		owner, visible = SourceAgent, true
	} else {
		owner = SourceHuman
	}
	act := s.beginActivity(source, "browser_admin", "open", nil, "打开 "+shortURL(rawURL))
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	res, callErr := s.callExt(pid, "tabs.open", map[string]any{
		"url": rawURL, "owner": owner, "visible": visible, "active": active, "source": source,
	}, 60*time.Second)
	if callErr != nil {
		return TabView{}, callErr
	}
	if r, ok := decodeRawTab(res["tab"]); ok {
		s.mu.Lock()
		s.lastProfile = pid
		s.mu.Unlock()
		v := s.upsertTab(pid, r)
		if w, ok := res["warning"].(string); ok && strings.TrimSpace(w) != "" {
			v.Notice = w
		}
		return v, nil
	}
	return TabView{}, fmt.Errorf("扩展未返回新标签页信息")
}

// CloseTab 关闭标签页。
func (s *Service) CloseTab(ref string, profileID uint, source string) error {
	needVisible := source == SourceAgent
	tab, err := s.requireTab(ref, profileID, needVisible)
	if err != nil {
		return err
	}
	act := s.beginActivity(source, "browser_admin", "close", &tab, "关闭标签页")
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	_, callErr = s.callExt(tab.ProfileID, "tabs.close", map[string]any{
		"tabId": tab.NativeID, "source": source,
	}, 20*time.Second)
	if callErr != nil {
		return callErr
	}
	s.removeTab(tab.ProfileID, tab.NativeID)
	return nil
}

// ActivateTab 把标签页切到前台（人工观察 Agent 操作时常用）。
func (s *Service) ActivateTab(ref string, profileID uint, source string) (TabView, error) {
	tab, err := s.requireTab(ref, profileID, source == SourceAgent)
	if err != nil {
		return TabView{}, err
	}
	act := s.beginActivity(source, "browser_admin", "activate", &tab, "切换到标签页前台")
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	_, callErr = s.callExt(tab.ProfileID, "tabs.activate", map[string]any{
		"tabId": tab.NativeID, "source": source,
	}, 20*time.Second)
	if callErr != nil {
		return TabView{}, callErr
	}
	var v TabView
	s.mu.Lock()
	for _, t := range s.tabs {
		if t.ProfileID == tab.ProfileID {
			t.Active = t.ID == tab.ID
		}
	}
	if t := s.tabs[tab.ID]; t != nil {
		s.lastProfile = tab.ProfileID
		v = t.view()
	}
	s.mu.Unlock()
	s.broadcastState()
	return v, nil
}

// SetTabVisible 人工修改标签页对 Agent 的可见性。该入口不向 MCP 暴露。
func (s *Service) SetTabVisible(ref string, visible bool, source string) (TabView, error) {
	if source != SourceHuman {
		return TabView{}, fmt.Errorf("标签页可见性只能由人工在面板修改")
	}
	tab, err := s.requireTab(ref, 0, false)
	if err != nil {
		return TabView{}, err
	}
	act := s.beginActivity(source, "browser_admin", "visibility", &tab,
		map[bool]string{true: "设为对 Agent 可见", false: "设为对 Agent 不可见"}[visible])
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	res, callErr := s.callExt(tab.ProfileID, "tabs.setVisible", map[string]any{
		"tabId": tab.NativeID, "visible": visible, "source": source,
	}, 20*time.Second)
	if callErr != nil {
		return TabView{}, callErr
	}
	s.mu.Lock()
	var v TabView
	if t := s.tabs[tab.ID]; t != nil {
		t.AgentVisible = visible
		t.UpdatedAt = time.Now()
		v = t.view()
	}
	s.mu.Unlock()
	if r, ok := decodeRawTab(res["tab"]); ok {
		v = s.upsertTab(tab.ProfileID, r)
	} else {
		s.broadcastState()
	}
	return v, nil
}

// Navigate 标签页导航。
func (s *Service) Navigate(ref string, profileID uint, rawURL, source string) (map[string]any, error) {
	tab, err := s.requireTab(ref, profileID, source == SourceAgent)
	if err != nil {
		return nil, err
	}
	if err := validAutomationURL(rawURL); err != nil {
		return nil, err
	}
	act := s.beginActivity(source, "browser_admin", "navigate", &tab, "导航到 "+shortURL(rawURL))
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	res, callErr := s.callExt(tab.ProfileID, "page.navigate", map[string]any{
		"tabId": tab.NativeID, "url": rawURL, "source": source, "waitMs": 15000,
	}, 45*time.Second)
	if callErr != nil {
		return nil, callErr
	}
	s.patchTabURL(tab.ID, rawURL, "")
	return res, nil
}

func (s *Service) patchTabURL(id, rawURL, title string) {
	s.mu.Lock()
	if t := s.tabs[id]; t != nil {
		if rawURL != "" {
			t.URL = rawURL
		}
		if title != "" {
			t.Title = title
		}
		t.UpdatedAt = time.Now()
	}
	s.mu.Unlock()
	s.broadcastState()
}

// History 后退/前进/刷新。
func (s *Service) History(ref string, profileID uint, action, source string) (map[string]any, error) {
	tab, err := s.requireTab(ref, profileID, source == SourceAgent)
	if err != nil {
		return nil, err
	}
	act := s.beginActivity(source, "browser_admin", action, &tab, map[string]string{
		"back": "后退", "forward": "前进", "reload": "刷新页面",
	}[action])
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	res, callErr := s.callExt(tab.ProfileID, "page."+action, map[string]any{
		"tabId": tab.NativeID, "source": source, "waitMs": 15000,
	}, 45*time.Second)
	return res, callErr
}

// Snapshot 读取页面文本与可交互元素。
func (s *Service) Snapshot(ref string, profileID uint, maxChars, maxElements int, source string) (map[string]any, error) {
	tab, err := s.requireTab(ref, profileID, source == SourceAgent)
	if err != nil {
		return nil, err
	}
	if maxChars <= 0 {
		maxChars = 8000
	}
	if maxChars > 40000 {
		maxChars = 40000
	}
	if maxElements <= 0 {
		maxElements = 120
	}
	if maxElements > 300 {
		maxElements = 300
	}
	act := s.beginActivity(source, "browser_admin", "snapshot", &tab, "读取页面结构")
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	return s.callExt(tab.ProfileID, "page.snapshot", map[string]any{
		"tabId": tab.NativeID, "source": source, "maxChars": maxChars, "maxElements": maxElements,
	}, 40*time.Second)
}

func targetSummary(target map[string]any) string {
	if ref, _ := target["ref"].(string); strings.TrimSpace(ref) != "" {
		return "元素 " + strings.TrimSpace(ref)
	}
	if sel, _ := target["selector"].(string); strings.TrimSpace(sel) != "" {
		return "选择器 " + sanitizeText(sel, 80)
	}
	if x, ok := target["x"]; ok {
		if y, ok2 := target["y"]; ok2 {
			return fmt.Sprintf("坐标 (%.0f, %.0f)", numArg(x), numArg(y))
		}
	}
	return "页面元素"
}

func numArg(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func (s *Service) pageAction(ref string, profileID uint, action, method string, target map[string]any, summary, source string, timeout time.Duration) (map[string]any, error) {
	tab, err := s.requireTab(ref, profileID, source == SourceAgent)
	if err != nil {
		return nil, err
	}
	params := map[string]any{"tabId": tab.NativeID, "source": source}
	for k, v := range target {
		params[k] = v
	}
	act := s.beginActivity(source, "browser_admin", action, &tab, summary)
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	return s.callExt(tab.ProfileID, method, params, timeout)
}

// Click 点击元素/坐标。
func (s *Service) Click(ref string, profileID uint, target map[string]any, source string) (map[string]any, error) {
	return s.pageAction(ref, profileID, "click", "page.click", target, "点击 "+targetSummary(target), source, 40*time.Second)
}

// Type 向输入框输入文本。
func (s *Service) Type(ref string, profileID uint, target map[string]any, text string, clear, submit bool, source string) (map[string]any, error) {
	if target == nil {
		target = map[string]any{}
	}
	target["text"] = text
	target["clear"] = clear
	target["submit"] = submit
	return s.pageAction(ref, profileID, "type", "page.type", target, fmt.Sprintf("输入 %d 个字符", len([]rune(text))), source, 40*time.Second)
}

// Press 发送按键。
func (s *Service) Press(ref string, profileID uint, key string, modifiers []string, source string) (map[string]any, error) {
	return s.pageAction(ref, profileID, "press", "page.press", map[string]any{
		"key": key, "modifiers": modifiers,
	}, "按键 "+sanitizeText(key, 40), source, 30*time.Second)
}

// Hover 悬停元素/坐标。
func (s *Service) Hover(ref string, profileID uint, target map[string]any, source string) (map[string]any, error) {
	return s.pageAction(ref, profileID, "hover", "page.hover", target, "悬停 "+targetSummary(target), source, 30*time.Second)
}

// Scroll 滚动页面或元素进入视野。
func (s *Service) Scroll(ref string, profileID uint, target map[string]any, deltaY int, source string) (map[string]any, error) {
	if target == nil {
		target = map[string]any{}
	}
	target["deltaY"] = deltaY
	return s.pageAction(ref, profileID, "scroll", "page.scroll", target, "滚动页面", source, 30*time.Second)
}

// Select 选择下拉选项。
func (s *Service) Select(ref string, profileID uint, target map[string]any, value string, source string) (map[string]any, error) {
	if target == nil {
		target = map[string]any{}
	}
	target["value"] = value
	return s.pageAction(ref, profileID, "select", "page.select", target, "选择下拉项", source, 30*time.Second)
}

// Logs 读取当前标签页的控制台/异常/网络诊断记录（需先附加过调试器）。
func (s *Service) Logs(ref string, profileID uint, limit int, source string) (map[string]any, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 300 {
		limit = 300
	}
	return s.pageAction(ref, profileID, "logs", "page.logs", map[string]any{
		"limit": limit,
	}, "读取控制台/网络日志", source, 30*time.Second)
}

// ClearLogs 清空当前标签页诊断记录。
func (s *Service) ClearLogs(ref string, profileID uint, source string) (map[string]any, error) {
	return s.pageAction(ref, profileID, "clear_logs", "page.clearLogs", map[string]any{},
		"清空控制台/网络日志", source, 20*time.Second)
}

// Wait 等待时间或选择器出现。
func (s *Service) Wait(ref string, profileID uint, selector string, ms int, source string) (map[string]any, error) {
	if ms <= 0 {
		ms = 1000
	}
	if ms > 30000 {
		ms = 30000
	}
	return s.pageAction(ref, profileID, "wait", "page.wait", map[string]any{
		"selector": selector, "ms": ms,
	}, fmt.Sprintf("等待 %d ms", ms), source, time.Duration(ms+15000)*time.Millisecond)
}

// Eval 在页面执行 JavaScript（高危动作，MCP 侧按 destructive 走 admin + confirm）。
func (s *Service) Eval(ref string, profileID uint, expression, source string) (map[string]any, error) {
	if strings.TrimSpace(expression) == "" {
		return nil, fmt.Errorf("eval 需要 expression")
	}
	return s.pageAction(ref, profileID, "eval", "page.eval", map[string]any{
		"expression": expression,
	}, fmt.Sprintf("执行脚本（%d 字符）", len([]rune(expression))), source, 40*time.Second)
}

// Screenshot 截取页面并写入预览缓存。source=agent 时记录活动。
func (s *Service) Screenshot(ref string, profileID uint, fullPage bool, source string) (*Screenshot, error) {
	if strings.TrimSpace(ref) == "" {
		r, err := s.defaultAgentTabRef()
		if err != nil {
			return nil, err
		}
		ref = r
	}
	needVisible := source == SourceAgent
	tab, err := s.requireTab(ref, profileID, needVisible)
	if err != nil {
		return nil, err
	}
	act := s.beginActivity(source, "browser_screenshot", "screenshot", &tab, "截取页面画面")
	var callErr error
	defer func() { s.finishActivity(act.ID, callErr) }()
	res, callErr := s.callExt(tab.ProfileID, "page.screenshot", map[string]any{
		"tabId": tab.NativeID, "fullPage": fullPage, "source": source,
	}, 45*time.Second)
	if callErr != nil {
		return nil, callErr
	}
	data, _ := res["data"].(string)
	mime, _ := res["mimeType"].(string)
	if mime == "" {
		mime = "image/jpeg"
	}
	bin, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(bin) == 0 {
		callErr = fmt.Errorf("扩展未返回有效截图")
		return nil, callErr
	}
	seq := s.storePreview(tab.ID, bin, mime)
	view := TabView{ID: tab.ID, ProfileID: tab.ProfileID, Title: tab.Title, URL: tab.URL}
	if v, ok := s.tabViewByRef(tab.ID); ok {
		view = v
	}
	return &Screenshot{Tab: view, Data: bin, Mime: mime, Seq: seq}, nil
}

// CapturePreview 人工预览：不写活动时间线，仅按需截一帧。
func (s *Service) CapturePreview(ref string) (int64, error) {
	tab, err := s.requireTab(ref, 0, false)
	if err != nil {
		return 0, err
	}
	res, err := s.callExt(tab.ProfileID, "page.screenshot", map[string]any{
		"tabId": tab.NativeID, "fullPage": false, "source": SourceHuman,
	}, 45*time.Second)
	if err != nil {
		return 0, err
	}
	data, _ := res["data"].(string)
	mime, _ := res["mimeType"].(string)
	if mime == "" {
		mime = "image/jpeg"
	}
	bin, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(bin) == 0 {
		return 0, fmt.Errorf("扩展未返回有效截图")
	}
	return s.storePreview(tab.ID, bin, mime), nil
}

// defaultAgentTabRef 选择默认可见标签页：优先最近操作 Profile 的活动标签，其次首个可见标签。
func (s *Service) defaultAgentTabRef() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	picked := ""
	pickedScore := -1
	for id, t := range s.tabs {
		if !t.AgentVisible || s.conns[t.ProfileID] == nil || !isAutomationURL(t.URL) {
			continue
		}
		score := 0
		if t.Active {
			score += 3
		}
		if t.ProfileID == s.lastProfile {
			score += 2
		}
		if t.Owner == SourceAgent {
			score += 1
		}
		if score > pickedScore {
			picked, pickedScore = id, score
		}
	}
	if picked == "" {
		return "", fmt.Errorf("当前没有对 Agent 可见的标签页；请先 action=open 或用 action=tabs 查看")
	}
	return picked, nil
}

// AgentTabs 只返回对 Agent 可见的标签页。
func (s *Service) AgentTabs(profileID uint) []TabView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TabView, 0, len(s.tabs))
	for _, t := range s.tabs {
		if profileID > 0 && t.ProfileID != profileID {
			continue
		}
		if s.conns[t.ProfileID] == nil {
			continue
		}
		if !isAutomationURL(t.URL) {
			continue
		}
		if t.AgentVisible {
			out = append(out, t.view())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Active != out[j].Active {
			return out[i].Active
		}
		if out[i].ProfileID != out[j].ProfileID {
			return out[i].ProfileID < out[j].ProfileID
		}
		return out[i].Index < out[j].Index
	})
	return out
}

// AgentState 给 Agent 的连接与可见标签摘要（不泄露隐藏标签 URL/标题）。
func (s *Service) AgentState() map[string]any {
	state := s.State()
	visible := s.AgentTabs(0)
	visibleIDs := make(map[string]bool, len(visible))
	for _, t := range visible {
		visibleIDs[t.ID] = true
	}
	running := 0
	recent := make([]Activity, 0, 10)
	for _, a := range state.Activities {
		if a.Source != SourceAgent {
			continue
		}
		if a.TabID != "" && !visibleIDs[a.TabID] {
			continue // 操作过的标签后来被人工隐藏/浏览器离线，不再把它的标题/URL 告诉 Agent
		}
		if a.Status == "running" {
			running++
		}
		if len(recent) < 10 {
			recent = append(recent, a)
		}
	}
	s.mu.Lock()
	hidden := 0
	for _, t := range s.tabs {
		if s.conns[t.ProfileID] != nil && !t.AgentVisible {
			hidden++
		}
	}
	s.mu.Unlock()
	return map[string]any{
		"profiles":      state.Profiles,
		"tabs":          visible,
		"visibleTabs":   len(visible),
		"hiddenTabs":    hidden,
		"running":       running,
		"recentActions": recent,
	}
}
