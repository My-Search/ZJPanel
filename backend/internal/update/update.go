package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/pkg"
)

var versionTagRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Service 版本检查与一键更新：
// 检查 = 拉取版本清单（GitHub releases/latest 或自定义 {version,url} JSON），semver 对比；
// 应用 = 后台任务 + 可观测状态机（state/phase/target/error 落盘 DataDir），按运行环境分流：
//   - compose 容器：镜像式更新（docker.go）。先 docker pull 新版本镜像（失败则不动部署文件）
//     → 把宿主机 compose 的 image 固化为具体版本 tag → 清理本地旧镜像（含 :latest 缓存）
//     → 用一次性容器延迟 compose up 重建（失败回滚 compose 并记失败）。
//     版本固化 + 旧缓存清理双管齐下，down/up 后不再回退；另外每次启动执行 SelfHeal 自愈。
//   - 非容器/本地：二进制式更新。从 GitHub Release 下载当前平台二进制，校验后原子替换自身并重启，
//     dist 内嵌一并生效；重启方式见 restart_*.go（Linux syscall.Exec 原位替换，PID 不变）。
//   更新必然会换掉进程，而面板会话是内存态：重启后页面只能靠公开的 /api/update/status
//   读到版本与结果（会话已失效），再由 OnBoot 按版本事实结算上次更新。

// releaseCacheTTL 版本清单短缓存：检查更新后用户通常马上点更新，
// 复用清单可省掉一次 GitHub API 往返（弱网下可达数十秒）；超时后重新拉取。
const releaseCacheTTL = 2 * time.Minute

// 更新状态机的四种状态。一次一键更新是后台任务：开始前 running，成功 done，失败 failed。
// 状态落盘到 DataDir/update-state.json——更新会替换进程/重建容器，
// 旧进程内存里的进度随之消失，只有落盘才能让重启后的新进程结算并让页面看到结果。
const (
	stateIdle    = "idle"
	stateRunning = "running"
	stateDone    = "done"
	stateFailed  = "failed"

	stateFileName = "update-state.json"
)

type Service struct {
	cfg       *pkg.Config
	container *containerUpdater // 非 nil = compose 容器环境，走镜像式更新

	cacheMu sync.Mutex
	cache   *releaseInfo
	cacheAt time.Time

	stateMu sync.Mutex
	state   updateState
}

// updateState 一次一键更新的可观测状态（落盘 + 内存同一份）。
// Phase 是给页面直接展示的人类可读阶段；Error 只在 failed 时有值。
type updateState struct {
	State     string `json:"state"`
	Phase     string `json:"phase,omitempty"`
	Target    string `json:"target,omitempty"` // 目标版本号（去 v 前缀）
	Error     string `json:"error,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

func New(cfg *pkg.Config) *Service {
	s := &Service{cfg: cfg, container: detectContainer(cfg)}
	s.state = s.loadState()
	if s.state.State == "" {
		s.state.State = stateIdle
	}
	return s
}

func CurrentVersion() string { return buildinfo.Version }

func nowString() string { return time.Now().Format(time.RFC3339) }

// sameVersion 版本号比较：忽略 v 前缀与首尾空白（镜像 tag 带 v、buildinfo 不带）。
func sameVersion(a, b string) bool {
	norm := func(v string) string {
		return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(v), "v"))
	}
	if a == "" || b == "" {
		return false
	}
	return norm(a) == norm(b)
}

// ---- 状态机与落盘 ----

func (s *Service) statePath() string {
	if s.cfg != nil && s.cfg.DataDir != "" {
		return filepath.Join(s.cfg.DataDir, stateFileName)
	}
	return ""
}

// loadState 读取上次落盘的状态；缺失/损坏都退回 idle（状态只是展示用，坏文件不能挡住启动）。
func (s *Service) loadState() updateState {
	p := s.statePath()
	if p == "" {
		return updateState{State: stateIdle}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return updateState{State: stateIdle}
	}
	var st updateState
	if err := json.Unmarshal(data, &st); err != nil {
		slog.Warn("面板更新：状态文件解析失败，按未更新处理", "err", err)
		return updateState{State: stateIdle}
	}
	if st.State == "" {
		st.State = stateIdle
	}
	return st
}

// persistLocked 原子落盘（tmp + rename）；写失败只告警，不影响更新流程。
func (s *Service) persistLocked() {
	p := s.statePath()
	if p == "" {
		return
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		slog.Warn("面板更新：状态写入失败", "err", err)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		slog.Warn("面板更新：状态落盘失败", "err", err)
	}
}

// setState 更新状态并落盘（调用方不必持锁）。
func (s *Service) setState(state, phase, target string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.state.State = state
	s.state.Phase = phase
	s.state.Error = ""
	if target != "" {
		s.state.Target = target
	}
	if s.state.StartedAt == "" {
		s.state.StartedAt = nowString()
	}
	s.state.UpdatedAt = nowString()
	s.persistLocked()
}

func (s *Service) setPhase(phase, target string) { s.setState(stateRunning, phase, target) }

// markDone 记录成功；页面据此立即结束等待。
func (s *Service) markDone(target string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.state.State = stateDone
	s.state.Phase = ""
	s.state.Error = ""
	if target != "" {
		s.state.Target = target
	}
	s.state.UpdatedAt = nowString()
	s.persistLocked()
}

func (s *Service) markFailed(msg string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.state.State = stateFailed
	s.state.Error = msg
	s.state.Phase = ""
	s.state.UpdatedAt = nowString()
	s.persistLocked()
	slog.Error("面板更新失败", "err", msg)
}

// begin 抢占更新任务：已有任务在跑时拒绝重复点击。
func (s *Service) begin() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.state.State == stateRunning {
		return false
	}
	s.state = updateState{
		State: stateRunning, Phase: i18n.L("update.phase_prepare", nil),
		StartedAt: nowString(), UpdatedAt: nowString(),
	}
	s.persistLocked()
	return true
}

// OnBoot 启动结算：状态文件仍是 running，说明更新流程把进程替换/容器重建掉了。
// 此时唯一可信的判据是「当前运行版本 == 目标版本」——目标达成即成功，否则说明更新没生效。
// 同时兼容 failed 状态的自愈：旧进程可能在容器即将停止的窗口里抢先写了 failed，
// 而新容器其实已经是目标版本，这里按版本事实纠正，避免页面误报失败。
func (s *Service) OnBoot() {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.state.State == stateIdle {
		return
	}
	cur, target := CurrentVersion(), s.state.Target
	if target != "" && sameVersion(cur, target) {
		if s.state.State != stateDone || s.state.Error != "" {
			s.state.State = stateDone
			s.state.Phase = ""
			s.state.Error = ""
			s.state.UpdatedAt = nowString()
			s.persistLocked()
			slog.Info("面板更新：已确认新版本生效", "version", cur)
		}
		return
	}
	if s.state.State == stateDone {
		// 旧的“已更新到 x”提示已不反映当前版本（如之后用 ./update.sh 升到其它版本）：清掉避免误报
		s.state = updateState{State: stateIdle, UpdatedAt: nowString()}
		s.persistLocked()
		return
	}
	if s.state.State != stateRunning {
		return
	}
	if target == "" {
		s.state.Error = i18n.L("update.state_interrupted", nil)
	} else {
		s.state.Error = i18n.L("update.state_version_unchanged",
			map[string]any{"current": cur, "target": target})
	}
	s.state.State = stateFailed
	s.state.Phase = ""
	s.state.UpdatedAt = nowString()
	s.persistLocked()
	slog.Warn("面板更新：上次更新未完成", "current", cur, "target", target, "detail", s.state.Error)
}

// Ack 清掉已完成/失败的提示（页面关闭提示卡时调用）；running 时不允许清除。
func (s *Service) Ack() {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.state.State == stateRunning {
		return
	}
	s.state = updateState{State: stateIdle, UpdatedAt: nowString()}
	s.persistLocked()
}

// State 当前状态 token（测试与日志用）。
func (s *Service) State() string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.state.State
}

// Status 页面轮询的只读状态。
// 关键点：未登录也要能读到 version——更新必然重启进程，而会话是内存态，重启后必失效；
// 若这里要求登录，页面只能永远收到 401（历史 bug："更新一直不完成"）。
// 对外只暴露更新状态与版本号，不含清单正文、下载地址等敏感信息。
func (s *Service) Status(authed bool) map[string]any {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	view := map[string]any{
		"state": s.state.State, "phase": s.state.Phase, "target": s.state.Target,
		"error": s.state.Error, "startedAt": s.state.StartedAt, "updatedAt": s.state.UpdatedAt,
	}
	if authed || s.state.State != stateIdle {
		view["version"] = CurrentVersion()
	}
	return view
}

// SelfHeal 启动自愈：容器环境下把 compose 的 image 固化到当前二进制版本，并清理本地旧镜像。
//
// 这是"面板二进制热更 / 旧镜像升级上来后，down/up 又回退"的根治补丁：
// 老逻辑只在用户点"一键更新"时才固化 compose，而二进制热更把版本号推到最新后，
// 检查更新显示"已是最新"，用户再无机会触发固化。改为进程每次启动即自愈，
// 不依赖用户操作；本地直跑（非容器）或版本不可固化时安全跳过。
func (s *Service) SelfHeal() {
	if s.container == nil {
		return
	}
	// dev / 空版本不固化（本地开发构建不应写 compose）。
	v := CurrentVersion()
	if v == "" || strings.Contains(v, "dev") || strings.Contains(v, "v0.0.0") {
		return
	}
	tag := "v" + strings.TrimPrefix(v, "v")
	target := s.container.imageRepo + ":" + tag
	if _, _, err := s.container.pinComposeImage(target); err != nil {
		slog.Warn("面板更新：启动自愈固化 compose 失败", "target", target, "err", err)
		return
	}
	slog.Info("面板更新：启动自愈已固化镜像并清理本地旧缓存", "image", target)
}

// releaseInfo 版本清单解析结果。
type releaseInfo struct {
	Tag         string           // GitHub tag（如 v0.1.8.1）；自定义清单为空
	Version     string           // 语义化版本（去 v 前缀）
	DownloadURL string           // 自定义清单提供的直链（GitHub 路径时为空，按 tag 拼接）
	SHA256      string           // 当前平台二进制的期望 SHA-256（GitHub Release assets.digest 或自定义 sha256 字段）
	Notes       string           // 自定义清单的更新说明
	Body        string           // GitHub Release 正文（最新版本）
	HTMLURL     string           // Release 页面地址
	PublishedAt string           // 发布时间（GitHub）
	Changelog   []ChangelogEntry // 自定义清单可选的逐版本日志
}

// ChangelogEntry 单个版本的更新日志；GitHub 来源的 Notes 为 Release 正文（markdown）。
type ChangelogEntry struct {
	Version string `json:"version"`
	Name    string `json:"name,omitempty"`
	Date    string `json:"date,omitempty"`
	Notes   string `json:"notes,omitempty"`
	URL     string `json:"url,omitempty"`
}

// fetchRelease 拉取并解析版本清单：GitHub releases/latest JSON（tag_name）或自定义 {version,downloadUrl}。
func (s *Service) fetchRelease() (*releaseInfo, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Get(s.cfg.UpdateURL)
	if err != nil {
		return nil, fmt.Errorf("版本清单拉取失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("版本清单拉取失败: HTTP %d", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	info := &releaseInfo{}
	if tn, ok := raw["tag_name"].(string); ok && tn != "" {
		// GitHub releases/latest
		if !versionTagRE.MatchString(tn) || strings.Contains(tn, "..") {
			return nil, fmt.Errorf("版本清单 tag_name 非法: %q", tn)
		}
		info.Tag = tn
		info.Version = strings.TrimPrefix(tn, "v")
		info.HTMLURL, _ = raw["html_url"].(string)
		info.Body, _ = raw["body"].(string)
		info.PublishedAt, _ = raw["published_at"].(string)
		info.SHA256 = extractAssetSHA256(raw["assets"], assetName())
	} else if v, ok := raw["version"].(string); ok && v != "" {
		if !versionTagRE.MatchString(v) || strings.Contains(v, "..") {
			return nil, fmt.Errorf("版本清单 version 非法: %q", v)
		}
		info.Version = strings.TrimPrefix(v, "v")
		info.DownloadURL, _ = raw["downloadUrl"].(string)
		info.SHA256, _ = raw["sha256"].(string)
		info.Notes, _ = raw["notes"].(string)
		info.HTMLURL, _ = raw["releaseUrl"].(string)
		if list, ok := raw["changelog"].([]any); ok {
			info.Changelog = parseManifestChangelog(list)
		}
	} else {
		return nil, fmt.Errorf("版本清单格式无法识别")
	}
	return info, nil
}

// parseManifestChangelog 解析自定义清单的可选 changelog 数组：
// [{"version":"1.7.0","date":"...","notes":"markdown","url":"..."}]（新版本在前）。
func parseManifestChangelog(items []any) []ChangelogEntry {
	out := make([]ChangelogEntry, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		v, _ := m["version"].(string)
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		if v == "" {
			continue
		}
		e := ChangelogEntry{Version: v}
		e.Name, _ = m["name"].(string)
		e.Date, _ = m["date"].(string)
		if e.Date == "" {
			e.Date, _ = m["publishedAt"].(string)
		}
		e.Notes, _ = m["notes"].(string)
		if e.Notes == "" {
			e.Notes, _ = m["body"].(string)
		}
		e.URL, _ = m["url"].(string)
		out = append(out, e)
	}
	return out
}

// extractAssetSHA256 从 GitHub Release assets 列表中提取目标文件的 digest（格式 "sha256:<hex>"）。
func extractAssetSHA256(assetsAny any, targetName string) string {
	assets, ok := assetsAny.([]any)
	if !ok {
		return ""
	}
	for _, item := range assets {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		if name != targetName {
			continue
		}
		if d, _ := m["digest"].(string); strings.HasPrefix(strings.ToLower(d), "sha256:") {
			return strings.TrimSpace(d[7:])
		}
	}
	return ""
}

// fetchReleaseCached 拉取版本清单并短缓存；并发调用共用同一次远端请求（避免检查与更新各拉一遍）。
func (s *Service) fetchReleaseCached() (*releaseInfo, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.cache != nil && time.Since(s.cacheAt) < releaseCacheTTL {
		info := *s.cache
		return &info, nil
	}
	info, err := s.fetchRelease()
	if err != nil {
		return nil, err
	}
	s.cache, s.cacheAt = info, time.Now()
	return info, nil
}

// checkResult 生成检查结果；不拉逐版本日志（由调用方按需追加/单独拉取）。
func (s *Service) checkResult(info *releaseInfo) (map[string]any, bool) {
	available := semverLess(CurrentVersion(), info.Version)
	mode := "binary"
	if s.container != nil {
		mode = "container"
	}
	res := map[string]any{
		"current": CurrentVersion(), "latest": info.Version, "updateAvailable": available,
		"url": info.DownloadURL, "notes": info.Notes, "releaseUrl": info.HTMLURL, "mode": mode,
	}
	return res, available
}

// CheckFast 面板页使用的快速检查：只拉小体积版本清单，日志由独立接口异步加载。
func (s *Service) CheckFast() (map[string]any, error) {
	info, err := s.fetchReleaseCached()
	if err != nil {
		return nil, err
	}
	res, _ := s.checkResult(info)
	return res, nil
}

// Check 完整检查（MCP/内部调用）：清单 + 逐版本日志，保持单次返回。
func (s *Service) Check() (map[string]any, error) {
	info, err := s.fetchReleaseCached()
	if err != nil {
		return nil, err
	}
	res, available := s.checkResult(info)
	if available {
		res["changelog"], res["changelogError"] = s.changelog(info)
	}
	return res, nil
}

// Changelog 仅拉取区间更新日志（面板页检查后异步调用）；无更新或清单拉取失败时返回错误。
func (s *Service) Changelog() ([]ChangelogEntry, string, error) {
	info, err := s.fetchReleaseCached()
	if err != nil {
		return nil, "", err
	}
	if !semverLess(CurrentVersion(), info.Version) {
		return []ChangelogEntry{}, "", nil
	}
	entries, errMsg := s.changelog(info)
	if entries == nil {
		entries = []ChangelogEntry{}
	}
	return entries, errMsg, nil
}

// containerImageTag 容器更新目标 tag：GitHub 用原始 tag，自定义清单按版本号拼 v 前缀。
func containerImageTag(info *releaseInfo) string {
	if info.Tag != "" {
		return info.Tag
	}
	return "v" + info.Version
}

// changelog 汇总「当前版本之后、最新版本及之前」的更新日志。
// GitHub 走 releases 列表逐版本取正文；自定义清单用可选 changelog 数组或 notes。
// 日志只为辅助阅读，拉取失败时仍回退最新版正文并返回原因，绝不阻断一键更新。
func (s *Service) changelog(info *releaseInfo) ([]ChangelogEntry, string) {
	if repo := githubRepo(s.cfg.UpdateURL); repo != "" && info.Tag != "" {
		entries, err := fetchGitHubChangelog(repo, CurrentVersion(), info.Version)
		if err == nil && len(entries) > 0 {
			return entries, ""
		}
		if len(entries) == 0 {
			if fb := latestChangelogEntry(info); fb != nil {
				entries = []ChangelogEntry{*fb}
			}
		}
		if err != nil {
			return entries, i18n.L("update.changelog_fetch_failed", map[string]any{"error": err.Error()})
		}
		return entries, ""
	}
	if len(info.Changelog) > 0 {
		if entries := filterChangelog(info.Changelog, CurrentVersion(), info.Version); len(entries) > 0 {
			return entries, ""
		}
	}
	if fb := latestChangelogEntry(info); fb != nil {
		return []ChangelogEntry{*fb}, ""
	}
	return nil, ""
}

// latestChangelogEntry 用版本清单里的最新版正文兜底；无正文也无页面时返回 nil。
func latestChangelogEntry(info *releaseInfo) *ChangelogEntry {
	notes := info.Body
	if notes == "" {
		notes = info.Notes
	}
	if notes == "" && info.HTMLURL == "" {
		return nil
	}
	return &ChangelogEntry{
		Version: info.Version, Date: info.PublishedAt, Notes: notes, URL: info.HTMLURL,
	}
}

// filterChangelog 筛选自定义清单日志：区间 (current, latest]，dev 构建只留最新版。
func filterChangelog(items []ChangelogEntry, current, latest string) []ChangelogEntry {
	dev := isDevVersion(current)
	out := make([]ChangelogEntry, 0, len(items))
	for _, e := range items {
		v := strings.TrimPrefix(strings.TrimSpace(e.Version), "v")
		if v == "" {
			continue
		}
		if dev {
			if v != latest {
				continue
			}
		} else if !semverLess(current, v) || semverLess(latest, v) {
			continue
		}
		e.Version = v
		out = append(out, e)
	}
	return out
}

func isDevVersion(v string) bool {
	return strings.HasPrefix(v, "0.0.0") || strings.Contains(v, "dev")
}

// ==================== GitHub Release 日志 ====================

const (
	githubReleasesPerPage = 30
	githubReleasesMaxPage = 5   // 最多回溯 150 个 Release，避免清单异常时无限翻页
	maxChangelogEntries   = 100 // 与前端折叠列表规模匹配；dev 构建另走单条
)

// githubRelease GitHub releases 列表中的单个 Release（只取展示所需字段）。
type githubRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
}

// fetchGitHubChangelog 分页拉取 GitHub Release 列表并汇总区间内版本；dev 构建只看最新版。
// 每页只取 30 条（GitHub 返回全文正文，100 条可达 1.5MB）；版本区间跨页时再继续拉取，
// 整轮最多 25s。不按单条时间序提前止页，避免回移植的低版本 release 截断后续日志。
func fetchGitHubChangelog(repo, current, latest string) ([]ChangelogEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 15 * time.Second}
	var out []ChangelogEntry
	dev := isDevVersion(current)
	for page := 1; page <= githubReleasesMaxPage; page++ {
		url := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=%d&page=%d",
			repo, githubReleasesPerPage, page)
		var rels []githubRelease
		if err := githubGetJSON(ctx, client, url, &rels); err != nil {
			return out, err
		}
		out = append(out, releasesToChangelog(rels, current, latest, dev)...)
		if len(out) >= maxChangelogEntries {
			return out[:maxChangelogEntries], nil
		}
		if len(rels) < githubReleasesPerPage {
			break // 最后一页
		}
		if dev && len(out) > 0 {
			break // dev 只展示最新版，无需继续回溯
		}
	}
	return out, nil
}

// releasesToChangelog 把一页 Release 转成日志区间 (current, latest]；跳过草稿/预发布。
func releasesToChangelog(rels []githubRelease, current, latest string, dev bool) []ChangelogEntry {
	out := make([]ChangelogEntry, 0, len(rels))
	for _, r := range rels {
		if r.Draft || r.Prerelease {
			continue
		}
		tag := strings.TrimSpace(r.TagName)
		if tag == "" || !versionTagRE.MatchString(tag) || strings.Contains(tag, "..") {
			continue
		}
		v := strings.TrimPrefix(tag, "v")
		if dev {
			if v != latest {
				continue
			}
		} else if !semverLess(current, v) || semverLess(latest, v) {
			continue // 不在 (current, latest] 区间
		}
		out = append(out, ChangelogEntry{
			Version: v, Name: strings.TrimSpace(r.Name), Date: r.PublishedAt,
			Notes: strings.TrimSpace(r.Body), URL: r.HTMLURL,
		})
	}
	return out
}

// githubGetJSON 拉取 GitHub API JSON；限流/网络错误都带中文上下文，供前端直接展示。
func githubGetJSON(ctx context.Context, client *http.Client, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "zjpanel-updater")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("网络请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 403 || resp.StatusCode == 429 {
			return fmt.Errorf("HTTP %d（GitHub API 限流，请稍后重试）", resp.StatusCode)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("响应解析失败: %w", err)
	}
	return nil
}

func semverLess(cur, latest string) bool {
	if cur == latest || latest == "" {
		return false
	}
	if strings.HasPrefix(cur, "0.0.0") || strings.Contains(cur, "dev") {
		return true // dev 版本永远提示可更新
	}
	c := splitSemver(cur)
	l := splitSemver(latest)
	for i := 0; i < 4; i++ {
		if l[i] > c[i] {
			return true
		}
		if l[i] < c[i] {
			return false
		}
	}
	return false
}

// splitSemver 解析版本号为最多 4 段整数（x.y.z.w，面板 tag 为 4 段；
// 此前 SplitN 3 段导致第 4 位补丁号被丢弃，0.1.8.0 与 0.1.8.1 判等、检查更新永远"已是最新"）。
// 缺失段按 0 处理（"1.8" 等价 "1.8.0.0"）。
func splitSemver(v string) [4]int {
	v = strings.TrimPrefix(v, "v")
	var out [4]int
	for i, part := range strings.Split(v, ".") {
		if i > 3 {
			break
		}
		n := 0
		for _, c := range part {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		out[i] = n
	}
	return out
}

// Apply 一键更新：立即返回，整个流程在后台推进（拉镜像/下载/替换/重建）。
//
// 为什么不再同步执行：前端是 30s 超时的 XHR，而容器拉镜像、二进制下载都可能是分钟级；
// 同步阻塞会让请求先超时，页面以为失败，实际后台还在跑——这也是"更新一直不完成"的一半原因。
// 现在流程状态经 Status 暴露：页面能看到真实阶段、失败原因，并在版本生效后自动刷新。
func (s *Service) Apply() (string, error) {
	if !s.begin() {
		return "", fmt.Errorf("%s", i18n.L("update.apply_in_progress", nil))
	}
	go s.runUpdate()
	return i18n.L("update.apply_started", nil), nil
}

// runUpdate 后台更新主流程：先拉清单确定目标版本，再按运行环境分流。
func (s *Service) runUpdate() {
	info, err := s.fetchReleaseCached()
	if err != nil {
		s.markFailed(err.Error())
		return
	}
	s.setPhase(i18n.L("update.phase_prepare", nil), info.Version)
	if s.container != nil {
		s.containerUpdate(info)
		return
	}
	s.binaryUpdate(info)
}

// containerUpdate 镜像式更新：先拉新镜像，成功后才改写 compose 并重建。
// 顺序很重要：拉取失败（网络/GHCR/私有）时不碰 compose，旧容器照常服务；
// 旧实现在重建阶段才由 compose 拉取，失败只写日志，页面与部署目录都看不到真相。
func (s *Service) containerUpdate(info *releaseInfo) {
	newImage := s.container.imageRepo + ":" + containerImageTag(info)
	s.setPhase(i18n.L("update.phase_pull", map[string]any{"image": newImage}), info.Version)
	if err := s.container.pull(newImage); err != nil {
		s.markFailed(err.Error())
		return
	}
	s.setPhase(i18n.L("update.phase_pin", nil), info.Version)
	composeFile, carrier, changed, err := s.container.prepare(newImage)
	if err != nil {
		s.markFailed(err.Error())
		return
	}
	s.setPhase(i18n.L("update.phase_recreate", nil), info.Version)
	go s.recreate(composeFile, carrier, changed, info.Version)
}

// recreate 用一次性容器重建自己：当前容器会被停止，重建由独立容器完成，
// 失败则回滚 compose 并记失败（页面可见），绝不把部署目录留在拉不到/起不来的 tag 上。
func (s *Service) recreate(composeFile, carrier string, changed bool, target string) {
	if err := s.container.recreate(composeFile, carrier); err != nil {
		if changed {
			s.container.rollbackCompose(composeFile)
		}
		s.markFailed(i18n.L("update.recreate_failed", map[string]any{"error": err.Error()}))
		return
	}
	// 正常情况下本进程此刻已被新容器取代，这段代码跑不到；
	// 若 compose 判定无需重建，等一会儿按版本核对，避免状态永远停在 running。
	time.Sleep(10 * time.Second)
	if sameVersion(CurrentVersion(), target) {
		s.markDone(target)
		return
	}
	s.markFailed(i18n.L("update.state_version_unchanged", map[string]any{
		"current": CurrentVersion(), "target": target,
	}))
}

// binaryUpdate 二进制式更新：下载 → 校验 → 原子替换 → 延迟重启（重启方式见 restart_*.go）。
func (s *Service) binaryUpdate(info *releaseInfo) {
	url := info.DownloadURL
	var repo string
	if url == "" {
		if info.Tag == "" {
			s.markFailed(i18n.L("update.apply_no_download_url", nil))
			return
		}
		repo = githubRepo(s.cfg.UpdateURL)
		if repo == "" {
			s.markFailed(i18n.L("update.apply_repo_unrecognized", map[string]any{"url": s.cfg.UpdateURL}))
			return
		}
		url = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, info.Tag, assetName())
	}
	s.setPhase(i18n.L("update.phase_download", nil), info.Version)
	data, err := download(url)
	if err != nil {
		s.markFailed(i18n.L("update.apply_download_failed", map[string]any{"error": err}))
		return
	}
	if err := validateBinary(data); err != nil {
		s.markFailed(err.Error())
		return
	}
	expectedHash := strings.ToLower(strings.TrimSpace(info.SHA256))
	if expectedHash == "" && repo != "" && info.Tag != "" {
		sumsURL := fmt.Sprintf("https://github.com/%s/releases/download/%s/SHA256SUMS", repo, info.Tag)
		if sumsData, serr := download(sumsURL); serr == nil {
			expectedHash = parseSHA256Sums(string(sumsData), assetName())
		}
	}
	if expectedHash != "" {
		gotHash := strings.ToLower(pkg.SHA256Hex(string(data)))
		if gotHash != expectedHash {
			s.markFailed(i18n.L("update.apply_hash_failed", map[string]any{
				"expected": expectedHash, "actual": gotHash,
			}))
			return
		}
	}
	s.setPhase(i18n.L("update.phase_replace", nil), info.Version)
	execPath, err := replaceSelf(data)
	if err != nil {
		s.markFailed(err.Error())
		return
	}
	s.setState(stateRunning, i18n.L("update.phase_restart", nil), info.Version)
	slog.Info("面板更新：新二进制已就位，准备重启", "version", info.Tag, "size", len(data))
	go restartAfter(execPath, 2*time.Second)
}

// assetName 当前平台对应的 Release 资产名（release.yml 产物命名一致）。
func assetName() string {
	name := fmt.Sprintf("zjpanel-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// githubRepo 从更新清单 URL 提取 owner/repo：
// https://api.github.com/repos/OWNER/REPO/releases/latest 或 https://github.com/OWNER/REPO/...。
func githubRepo(updateURL string) string {
	for _, marker := range []string{"api.github.com/repos/", "github.com/"} {
		if i := strings.Index(updateURL, marker); i >= 0 {
			rest := updateURL[i+len(marker):]
			parts := strings.Split(strings.Split(rest, "?")[0], "/")
			if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
				return parts[0] + "/" + parts[1]
			}
		}
	}
	return ""
}

// download 拉取二进制；配置了 ZJPANEL_GH_MIRROR（ghproxy 类前缀，如 https://ghfast.top）时镜像优先，直链兜底。
func download(url string) ([]byte, error) {
	urls := []string{url}
	if m := strings.TrimRight(os.Getenv("ZJPANEL_GH_MIRROR"), "/"); m != "" {
		urls = []string{m + "/" + url, url}
	}
	var errs []error
	for _, u := range urls {
		data, err := httpGet(u)
		if err == nil {
			return data, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", u, err))
	}
	return nil, errors.Join(errs...)
}

func httpGet(url string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "zjpanel-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

// validateBinary 基础校验：足够大 + 平台可执行格式魔数，防止把 404 页面/损坏文件当二进制替换。
func validateBinary(data []byte) error {
	if len(data) < 4<<20 {
		return fmt.Errorf("下载内容过小（%d KB），不是有效的面板二进制", len(data)/1024)
	}
	if bytes.HasPrefix(data, []byte("\x7fELF")) || bytes.HasPrefix(data, []byte("MZ")) {
		return nil // ELF（linux/darwin）或 PE（windows）
	}
	return fmt.Errorf("下载内容不是有效的可执行文件（缺少 ELF/PE 头）")
}

// parseSHA256Sums 从 SHA256SUMS 内容中提取指定资产的 64 位 hex 校验和。
func parseSHA256Sums(sumsContent, targetName string) string {
	for _, line := range strings.Split(sumsContent, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 {
			name := strings.TrimPrefix(fields[1], "*")
			if filepath.Base(name) == targetName && len(fields[0]) == 64 {
				return strings.ToLower(fields[0])
			}
		}
	}
	return ""
}

// replaceSelf 原子替换当前可执行文件（参考 octopus）：旧文件改名 .old → 新文件写入原路径，失败回滚。
// Windows 允许改名运行中的 exe（映射句柄仍有效）；返回替换后的可执行路径（供重启）。
func replaceSelf(data []byte) (string, error) {
	execPath, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		execPath = resolved
	}
	perm := os.FileMode(0o755)
	if info, err := os.Stat(execPath); err == nil {
		perm = info.Mode().Perm()
	}
	tmpPath := execPath + ".new"
	if err := os.WriteFile(tmpPath, data, perm); err != nil {
		return "", fmt.Errorf("写入新二进制失败: %w", err)
	}
	oldPath := execPath + ".old"
	_ = os.Remove(oldPath) // 清理上次更新残留（Windows 下运行中删不掉，忽略）
	if err := os.Rename(execPath, oldPath); err != nil {
		return "", fmt.Errorf("备份旧二进制失败: %w", err)
	}
	if err := os.Rename(tmpPath, execPath); err != nil {
		_ = os.Rename(oldPath, execPath) // 回滚，保持可运行状态
		return "", fmt.Errorf("替换二进制失败（已回滚）: %w", err)
	}
	return execPath, nil
}

// restartAfter 延迟重启：先让 HTTP 响应送达，再替换进程镜像。
func restartAfter(execPath string, d time.Duration) {
	time.Sleep(d)
	slog.Info("面板更新：正在重启进程 ...")
	restartSelf(execPath)
}
