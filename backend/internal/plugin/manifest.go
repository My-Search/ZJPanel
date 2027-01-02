package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/plugin/worker"
	sdk "zjpanel/backend/sdk/plugin"
)

// Manifest 是外部插件唯一的元数据来源；查看设置和授权时不执行任何源码。
type Manifest struct {
	sdk.Meta      `yaml:",inline"`
	APIVersion    int    `yaml:"apiVersion" json:"apiVersion"`
	Author        string `yaml:"author" json:"author"`
	License       string `yaml:"license" json:"license"`
	Homepage      string `yaml:"homepage" json:"homepage"`
	Repository    string `yaml:"repository" json:"repository"`
	Compatibility struct {
		Panel string `yaml:"panel" json:"panel"`
	} `yaml:"compatibility" json:"compatibility"`
	Dependencies map[string]string `yaml:"dependencies" json:"dependencies"`
	// 按新键 → 旧键迁移设置，升级事务失败不会覆盖原值。
	RenameSettings map[string]string `yaml:"renameSettings" json:"renameSettings"`
}

func parseManifestBytes(b []byte) (*Manifest, error) {
	var mf Manifest
	if err := yaml.Unmarshal(b, &mf); err != nil {
		return nil, fmt.Errorf("plugin.yaml: %w", err)
	}
	if !ValidID(mf.ID) || mf.ID == "core" || mf.ID == "builtin" {
		return nil, fmt.Errorf("plugin.yaml id: %q", mf.ID)
	}
	if mf.APIVersion == 0 {
		mf.APIVersion = 1
	}
	return &mf, nil
}

func loadManifest(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		return nil, err
	}
	return parseManifestBytes(b)
}

func version(v string) string { return "v" + strings.TrimPrefix(v, "v") }

// 空的版本只检查约束语法，实际解析依赖时再比较已运行实例的版本。
func matchesVersion(v, constraint string) bool {
	if constraint == "" || constraint == "*" {
		return true
	}
	terms := strings.Fields(constraint)
	if len(terms) == 0 || (v != "" && !semver.IsValid(version(v))) {
		return false
	}
	for _, term := range terms {
		want := strings.TrimLeft(term, "<>=")
		if !semver.IsValid(version(want)) {
			return false
		}
		cmp := semver.Compare(version(v), version(want))
		var match bool
		switch strings.TrimSuffix(term, want) {
		case "", "=":
			match = cmp == 0
		case "<":
			match = cmp < 0
		case "<=":
			match = cmp <= 0
		case ">":
			match = cmp > 0
		case ">=":
			match = cmp >= 0
		default:
			return false
		}
		if v != "" && !match {
			return false
		}
	}
	return true
}

func satisfies(v, constraint string) bool {
	return (v != "" || constraint == "" || constraint == "*") && matchesVersion(v, constraint)
}

var menuPath = regexp.MustCompile(`^/[\w./~-]*(\?[^#]*)?$`)
var iconNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// notifyTypeKey 插件内通知类型 key：小写字母/数字/下划线/短横线，宿主统一加 <插件ID>. 前缀。
var notifyTypeKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

func (mf *Manifest) validate() error {
	if mf.Icon != "" && !iconNameRe.MatchString(mf.Icon) {
		return fmt.Errorf("icon: %q", mf.Icon)
	}
	if mf.APIVersion != 1 || mf.Name == "" || !semver.IsValid(version(mf.Version)) || !satisfies(buildinfo.Version, mf.Compatibility.Panel) {
		return fmt.Errorf("plugin.yaml: name=%q apiVersion=%d version=%s panel=%s (%s)", mf.Name, mf.APIVersion, mf.Version, mf.Compatibility.Panel, buildinfo.Version)
	}
	for id, constraint := range mf.Dependencies {
		if !ValidID(id) || id == mf.ID || !matchesVersion("", constraint) {
			return fmt.Errorf("dependencies: %s", id)
		}
	}
	for _, perm := range mf.Permissions {
		if !worker.KnownPermission(perm) {
			return fmt.Errorf("permissions: %s", perm)
		}
	}
	paths := map[string]bool{}
	for _, menu := range mf.Menu {
		path, _, _ := strings.Cut(menu.Path, "?")
		if paths[menu.Path] || !slices.Contains(mf.Permissions, "ui") || !menuPath.MatchString(menu.Path) || slices.Contains(strings.Split(path, "/"), "..") {
			return fmt.Errorf("menu: %s (permissions: ui)", menu.Path)
		}
		paths[menu.Path] = true
	}
	keys := map[string]bool{}
	for _, d := range mf.Settings {
		if d.Key == "" || keys[d.Key] || !slices.Contains([]string{"text", "textarea", "password", "switch", "select"}, d.Type) || d.Type == "password" && d.Default != "" {
			return fmt.Errorf("settings: %q", d.Key)
		}
		keys[d.Key] = true
	}
	if len(mf.NotifyTypes) > 32 {
		return fmt.Errorf("notifyTypes: too many (%d)", len(mf.NotifyTypes))
	}
	if len(mf.NotifyTypes) > 0 && !slices.Contains(mf.Permissions, "notify.send") {
		return fmt.Errorf("notifyTypes: requires permission notify.send")
	}
	seenNotify := map[string]bool{}
	for _, t := range mf.NotifyTypes {
		if !notifyTypeKey.MatchString(t.Key) || seenNotify[t.Key] || strings.TrimSpace(t.Title) == "" {
			return fmt.Errorf("notifyTypes: %q", t.Key)
		}
		if t.Level != "" && !slices.Contains([]string{"info", "warn", "error"}, t.Level) {
			return fmt.Errorf("notifyTypes: %s level=%q", t.Key, t.Level)
		}
		if utf8.RuneCountInString(t.Title) > 100 || utf8.RuneCountInString(t.Description) > 300 {
			return fmt.Errorf("notifyTypes: %s text too long", t.Key)
		}
		seenNotify[t.Key] = true
	}
	sources := map[string]bool{}
	for key, old := range mf.RenameSettings {
		if !keys[key] || keys[old] || old == "" || sources[old] {
			return fmt.Errorf("renameSettings: %s", key)
		}
		sources[old] = true
	}
	return nil
}
