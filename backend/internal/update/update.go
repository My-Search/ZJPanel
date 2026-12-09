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
// 应用 = 按运行环境分两条路径（见 docker.go 的 detectContainer）：
//   - compose 容器：镜像式更新（docker.go）。把宿主机 compose 的 image 固化为具体版本 tag →
//     清理本地旧镜像（含 :latest 缓存）→ 用一次性容器延迟重建，由 compose up 拉取新镜像。
//     版本固化 + 旧缓存清理双管齐下，down/up 后不再回退；另外每次启动执行 SelfHeal 自愈，
//     即使是被二进制热更上来的环境，也会在启动后把 compose 固化、清掉旧镜像。
//   - 非容器/本地：二进制式更新。从 GitHub Release 下载当前平台二进制，校验后原子替换自身并重启，
//     dist 内嵌一并生效；重启方式见 restart_*.go（Linux syscall.Exec 原位替换，PID 不变）。

// releaseCacheTTL 版本清单短缓存：检查更新后用户通常马上点更新，
// 复用清单可省掉一次 GitHub API 往返（弱网下可达数十秒）；超时后重新拉取。
const releaseCacheTTL = 2 * time.Minute

type Service struct {
	cfg       *pkg.Config
	container *containerUpdater // 非 nil = compose 容器环境，走镜像式更新

	mu sync.Mutex // 防并发重复更新

	cacheMu sync.Mutex
	cache   *releaseInfo
	cacheAt time.Time
}

func New(cfg *pkg.Config) *Service {
	return &Service{cfg: cfg, container: detectContainer(cfg)}
}

func CurrentVersion() string { return buildinfo.Version }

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
	if _, err := s.container.pinComposeImage(target); err != nil {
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

// Apply 一键更新：下载新二进制 → 校验 → 原子替换自身 → 延迟重启进程。
func (s *Service) Apply() (string, error) {
	if !s.mu.TryLock() {
		return "", fmt.Errorf("%s", i18n.L("update.apply_in_progress", nil))
	}
	defer s.mu.Unlock()

	info, err := s.fetchReleaseCached()
	if err != nil {
		return "", err
	}

	// compose 容器环境：走镜像式更新（固化 compose tag → 清理本地旧镜像 → 重建时由 compose 拉取），
	// 版本固化 + 旧缓存清理，down/up 之后不再回退。检查阶段的预拉取若仍在进行则先取消，
	// 避免与 compose 并发拉同一镜像；已下载层会被正式拉取续传。
	if s.container != nil {
		return s.container.apply(containerImageTag(info))
	}

	url := info.DownloadURL
	var repo string
	if url == "" {
		if info.Tag == "" {
			return "", fmt.Errorf("%s", i18n.L("update.apply_no_download_url", nil))
		}
		repo = githubRepo(s.cfg.UpdateURL)
		if repo == "" {
			return "", fmt.Errorf("%s", i18n.L("update.apply_repo_unrecognized", map[string]any{"url": s.cfg.UpdateURL}))
		}
		url = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, info.Tag, assetName())
	}
	data, err := download(url)
	if err != nil {
		return "", fmt.Errorf("%s", i18n.L("update.apply_download_failed", map[string]any{"error": err}))
	}
	if err := validateBinary(data); err != nil {
		return "", err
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
			return "", fmt.Errorf("%s", i18n.L("update.apply_hash_failed", map[string]any{
				"expected": expectedHash, "actual": gotHash,
			}))
		}
	}
	execPath, err := replaceSelf(data)
	if err != nil {
		return "", err
	}
	slog.Info("面板更新：新二进制已就位，准备重启", "version", info.Tag, "size", len(data))
	go restartAfter(execPath, 2*time.Second)
	return i18n.L("update.apply_binary_ready", map[string]any{
		"tag": info.Tag, "size": fmt.Sprintf("%.1f", float64(len(data))/(1<<20)),
	}), nil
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
