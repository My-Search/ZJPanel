package plugin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
	"gorm.io/gorm"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/model"
)

const AutoUpdateSettingKey = "plugin.auto_update"

const (
	updatesCacheTTL    = 10 * time.Minute
	autoUpdateInterval = 6 * time.Hour
)

var githubReleaseTag = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
var repoPartRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

type PluginUpdate struct {
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Source      string   `json:"source"`
	SHA256      string   `json:"sha256,omitempty"`
	URL         string   `json:"url,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

func AutoUpdateEnabled(db *gorm.DB) bool {
	if db == nil {
		return true
	}
	var rec model.Setting
	if err := db.Where("key = ?", AutoUpdateSettingKey).First(&rec).Error; err != nil {
		return true
	}
	return strings.TrimSpace(rec.Value) != "false"
}

func parseGitHubRepo(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if repoShorthand.MatchString(s) {
		parts := strings.SplitN(s, "/", 2)
		repo := strings.TrimSuffix(parts[1], ".git")
		if validRepoPart(parts[0]) && validRepoPart(repo) {
			return parts[0] + "/" + repo, true
		}
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "www.github.com" {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return "", false
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if !validRepoPart(parts[0]) || !validRepoPart(repo) {
		return "", false
	}
	return parts[0] + "/" + repo, true
}

func validRepoPart(s string) bool {
	return s != "" && s != "." && s != ".." && repoPartRe.MatchString(s)
}

func (m *Manager) updatesSnapshot() map[string]PluginUpdate {
	m.updatesMu.Lock()
	defer m.updatesMu.Unlock()
	out := make(map[string]PluginUpdate, len(m.updates))
	for k, v := range m.updates {
		out[k] = v
	}
	return out
}

func (m *Manager) dropCachedUpdate(id string) {
	m.updatesMu.Lock()
	delete(m.updates, id)
	m.updatesMu.Unlock()
}

func (m *Manager) RefreshUpdates(ctx context.Context, force bool) map[string]PluginUpdate {
	m.updatesFetchMu.Lock()
	defer m.updatesFetchMu.Unlock()
	m.updatesMu.Lock()
	fresh := !force && !m.updatesAt.IsZero() && time.Since(m.updatesAt) < updatesCacheTTL
	cached := make(map[string]PluginUpdate, len(m.updates))
	for k, v := range m.updates {
		cached[k] = v
	}
	m.updatesMu.Unlock()
	if fresh {
		return cached
	}

	installed := m.List()
	next := map[string]PluginUpdate{}
	byID := map[string]PluginInfo{}
	var records []model.PluginRecord
	_ = m.db.Find(&records).Error
	repoByID := map[string]string{}
	for _, r := range records {
		if repo, ok := parseGitHubRepo(r.SourceURL); ok {
			repoByID[r.PluginID] = repo
		}
	}
	for _, p := range installed {
		if p.Builtin || p.Problem != "" {
			continue
		}
		byID[p.ID] = p
		if _, ok := repoByID[p.ID]; !ok {
			if repo, ok := parseGitHubRepo(p.Repository); ok {
				repoByID[p.ID] = repo
			}
		}
	}

	if CatalogConfigured() {
		catCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		entries, err := Catalog(catCtx)
		cancel()
		if err != nil {
			slog.Warn("插件目录更新检查失败", "err", err)
		} else {
			for _, e := range entries {
				p, ok := byID[e.ID]
				if ok && semver.Compare(version(e.Version), version(p.Version)) > 0 {
					next[e.ID] = PluginUpdate{ID: e.ID, Version: e.Version, Source: "catalog", SHA256: e.SHA256, Permissions: e.Permissions}
				}
			}
		}
	}

	type ghTarget struct {
		id      string
		repo    string
		current string
	}
	var targets []ghTarget
	for id, repo := range repoByID {
		if _, ok := next[id]; ok {
			continue
		}
		p := byID[id]
		targets = append(targets, ghTarget{id: id, repo: repo, current: p.Version})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].id < targets[j].id })
	if len(targets) > 0 {
		ghCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		results := make([]PluginUpdate, len(targets))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for i, t := range targets {
			wg.Add(1)
			go func(i int, t ghTarget) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ghCtx.Done():
					return
				}
				if u, ok := latestGitHubPluginRelease(ghCtx, t.id, t.repo, t.current); ok {
					results[i] = u
				}
			}(i, t)
		}
		wg.Wait()
		cancel()
		for _, u := range results {
			if u.ID != "" {
				next[u.ID] = u
			}
		}
	}

	m.updatesMu.Lock()
	m.updates = next
	m.updatesAt = time.Now()
	out := make(map[string]PluginUpdate, len(next))
	for k, v := range next {
		out[k] = v
	}
	m.updatesMu.Unlock()
	return out
}

func latestGitHubPluginRelease(ctx context.Context, id, repo, current string) (PluginUpdate, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return PluginUpdate{}, false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ZJPanel-PluginUpdater")
	res, err := extmcp.PublicHTTPSClient().Do(req)
	if err != nil {
		return PluginUpdate{}, false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return PluginUpdate{}, false
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if json.NewDecoder(res.Body).Decode(&rel) != nil || !githubReleaseTag.MatchString(rel.TagName) {
		return PluginUpdate{}, false
	}
	ver := strings.TrimPrefix(rel.TagName, "v")
	if !semver.IsValid(version(ver)) || semver.Compare(version(ver), version(current)) <= 0 {
		return PluginUpdate{}, false
	}
	zipURL := ""
	for _, a := range rel.Assets {
		if !strings.HasSuffix(strings.ToLower(a.Name), ".zip") || a.BrowserDownloadURL == "" {
			continue
		}
		if _, err := NormalizeGitHubURL(a.BrowserDownloadURL); err != nil {
			continue
		}
		if zipURL == "" {
			zipURL = a.BrowserDownloadURL
		}
		if strings.Contains(strings.ToLower(a.Name), strings.ToLower(id)) {
			zipURL = a.BrowserDownloadURL
			break
		}
	}
	if zipURL == "" {
		candidate := "https://github.com/" + repo + "/archive/refs/tags/" + rel.TagName + ".zip"
		if _, err := NormalizeGitHubURL(candidate); err != nil {
			return PluginUpdate{}, false
		}
		zipURL = candidate
	}
	return PluginUpdate{ID: id, Version: ver, Source: "github", URL: zipURL}, true
}

func (m *Manager) AutoUpdatePlugins(ctx context.Context) (int, error) {
	if !AutoUpdateEnabled(m.db) {
		return 0, nil
	}
	updates := m.RefreshUpdates(ctx, true)
	ids := make([]string, 0, len(updates))
	for id := range updates {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	current := map[string]PluginInfo{}
	for _, p := range m.List() {
		current[p.ID] = p
	}
	count := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return count, ctx.Err()
		}
		p, ok := current[id]
		if !ok || p.Builtin || !p.Approved || p.Problem != "" || p.Draining {
			continue
		}
		u := updates[id]
		var data []byte
		var err error
		if u.Source == "catalog" {
			data, err = DownloadCatalog(ctx, u.ID, u.SHA256)
		} else if u.Source == "github" {
			data, _, err = DownloadGitHubZip(u.URL)
		} else {
			continue
		}
		if err != nil {
			slog.Warn("插件自动更新下载失败", "id", id, "err", err)
			m.logFor(id).add("auto update download failed: " + err.Error())
			continue
		}
		preview, err := Inspect(data)
		if err != nil || preview.ID != id || preview.Version != u.Version || semver.Compare(version(preview.Version), version(p.Version)) <= 0 {
			m.logFor(id).add("auto update skipped: package metadata mismatch")
			continue
		}
		if !permissionSubset(preview.Permissions, p.Permissions) {
			m.logFor(id).add("auto update skipped: new permissions require review (" + strings.Join(preview.Permissions, ",") + ")")
			continue
		}
		if err := m.Upgrade(id, data, preview.Digest, u.Source); err != nil {
			slog.Warn("插件自动更新失败", "id", id, "err", err)
			m.logFor(id).add("auto update failed: " + err.Error())
			continue
		}
		m.dropCachedUpdate(id)
		count++
	}
	return count, nil
}

func permissionSubset(want, allowed []string) bool {
	set := make(map[string]bool, len(allowed))
	for _, p := range allowed {
		set[p] = true
	}
	for _, p := range want {
		if !set[p] {
			return false
		}
	}
	return true
}

func (m *Manager) StartAutoUpdate() {
	if m.autoStop == nil {
		m.autoStop = make(chan struct{})
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-m.autoStop:
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer cancel()
		timer := time.NewTimer(2 * time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if AutoUpdateEnabled(m.db) {
					runCtx, stop := context.WithTimeout(ctx, 3*time.Minute)
					if n, _ := m.AutoUpdatePlugins(runCtx); n > 0 {
						slog.Info("插件自动更新完成", "count", n)
					}
					stop()
				}
				timer.Reset(autoUpdateInterval)
			}
		}
	}()
}
