package plugin

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"zjpanel/backend/internal/model"
)

func buildZipFixture(t *testing.T, dir, name, id, ver, keyFile, extraPerms string) string {
	t.Helper()
	ctx := context.Background()
	if keyFile != "" {
		if _, err := os.Stat(keyFile); os.IsNotExist(err) {
			if err := RunCLI(ctx, []string{"keygen", keyFile}); err != nil {
				t.Fatal(err)
			}
		}
	}
	srcDir := filepath.Join(dir, id+"-"+ver)
	if err := os.MkdirAll(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "id: " + id + "\nname: " + id + "\nversion: " + ver + "\nicon: rocket\npermissions: [http.route" + extraPerms + "]\n"
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	source := "package main\nimport sdk \"zjpanel/backend/sdk/plugin\"\ntype P struct{}\nfunc New() sdk.Plugin { return &P{} }\nfunc (p *P) Meta() sdk.Meta { return sdk.Meta{ID:\"" + id + "\", Version:\"" + ver + "\"} }\nfunc (p *P) OnInit(c sdk.Context) error { return nil }\nfunc (p *P) OnShutdown() {}\n"
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name)
	args := []string{"build", srcDir, out}
	if keyFile != "" {
		args = append(args, keyFile)
	}
	if err := RunCLI(ctx, args); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIconManifestValidationAndList(t *testing.T) {
	mf, err := parseManifestBytes([]byte("id: iconplug\nname: Icon\nversion: 1.0.0\nicon: rocket\n"))
	if err != nil || mf.Icon != "rocket" {
		t.Fatal("icon 字段解析失败", err)
	}
	if err := mf.validate(); err != nil {
		t.Fatal("合法 icon 被拒绝", err)
	}
	bad, err := parseManifestBytes([]byte("id: iconplug\nname: Icon\nversion: 1.0.0\nicon: 'Bad Icon!'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := bad.validate(); err == nil {
		t.Fatal("非法 icon 未被拒绝")
	}

	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	zipData := pluginZip(t, "id: iconplug\nname: Icon\nversion: 1.0.0\nicon: database\npermissions: [ui]\nmenu:\n  - {title: Icon, path: /}\n", "package main\nimport sdk \"zjpanel/backend/sdk/plugin\"\ntype P struct{}\nfunc New() sdk.Plugin { return &P{} }\nfunc (p *P) Meta() sdk.Meta { return sdk.Meta{ID:\"iconplug\",Version:\"1.0.0\"} }\nfunc (p *P) OnInit(c sdk.Context) error { return nil }\nfunc (p *P) OnShutdown() {}\n")
	if _, err := m.InstallZip(zipData); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range m.List() {
		if item.ID == "iconplug" {
			found = true
			if item.Icon != "database" {
				t.Fatalf("PluginInfo.Icon = %q, want database", item.Icon)
			}
		}
	}
	if !found {
		t.Fatal("列表缺少 iconplug")
	}
}

func TestIncrementalCatalogPublish(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "signing.key")
	other := buildZipFixture(t, dir, "other-1.0.0.zip", "other", "1.0.0", keyFile, "")
	sample1 := buildZipFixture(t, dir, "sample-1.0.0.zip", "sample", "1.0.0", keyFile, "")
	index := filepath.Join(dir, "index.json")
	ctx := context.Background()
	if err := RunCLI(ctx, []string{"catalog", keyFile, index, sample1, other}); err != nil {
		t.Fatal(err)
	}
	sample2 := buildZipFixture(t, dir, "sample-1.1.0.zip", "sample", "1.1.0", keyFile, "")
	if err := RunCLI(ctx, []string{"catalog", keyFile, index, sample2}); err != nil {
		t.Fatal("增量发版失败:", err)
	}
	key, err := signingKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(catalogKey, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	raw, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseCatalog(raw)
	if err != nil || len(entries) != 2 {
		t.Fatalf("目录条目数错误: %v %+v", err, entries)
	}
	versions := map[string]string{}
	for _, e := range entries {
		versions[e.ID] = e.Version
	}
	if versions["sample"] != "1.1.0" || versions["other"] != "1.0.0" {
		t.Fatalf("增量合并未保留其它插件或替换目标版本: %+v", versions)
	}
	otherKey := filepath.Join(dir, "other.key")
	if err := RunCLI(ctx, []string{"keygen", otherKey}); err != nil {
		t.Fatal(err)
	}
	if err := RunCLI(ctx, []string{"catalog", otherKey, index, sample2}); err == nil {
		t.Fatal("用不同私钥改写已有目录未被拒绝")
	}
}

func TestAutoUpdateFromCatalogAndPermissionGate(t *testing.T) {
	dir := t.TempDir()
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	if err := m.db.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	if !AutoUpdateEnabled(m.db) {
		t.Fatal("自动更新默认应为开启")
	}

	sample1 := buildZipFixture(t, dir, "sample-1.0.0.zip", "sample", "1.0.0", "", "")
	sample2 := buildZipFixture(t, dir, "sample-1.2.0.zip", "sample", "1.2.0", "", "")
	perm1 := buildZipFixture(t, dir, "permplug-1.1.0.zip", "permplug", "1.1.0", "", "")
	perm2 := buildZipFixture(t, dir, "permplug-1.2.0.zip", "permplug", "1.2.0", "", ",network.http")

	keyFile := filepath.Join(dir, "cat.key")
	if err := RunCLI(context.Background(), []string{"keygen", keyFile}); err != nil {
		t.Fatal(err)
	}
	key, err := signingKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, "catalog", "index.json")
	if err := os.MkdirAll(filepath.Dir(index), 0700); err != nil {
		t.Fatal(err)
	}
	copyInto := func(src string) string {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(index), filepath.Base(src)), data, 0600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	entries := []CatalogEntry{
		{ID: "sample", Name: "sample", Version: "1.2.0", File: "sample-1.2.0.zip", SHA256: copyInto(sample2)},
		{ID: "permplug", Name: "permplug", Version: "1.2.0", File: "permplug-1.2.0.zip", SHA256: copyInto(perm2)},
	}
	signed, err := signedCatalog(entries, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(entries); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, signed, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(catalogURL, index)
	t.Setenv(catalogKey, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))

	installApproved(t, m, mustReadFixture(t, sample1))
	installApproved(t, m, mustReadFixture(t, perm1))

	updates := m.RefreshUpdates(context.Background(), true)
	if len(updates) != 2 || updates["sample"].Version != "1.2.0" {
		t.Fatalf("RefreshUpdates 结果不符: %+v", updates)
	}
	n, err := m.AutoUpdatePlugins(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("AutoUpdatePlugins n=%d err=%v, want 1", n, err)
	}
	got := map[string]string{}
	for _, p := range m.List() {
		got[p.ID] = p.Version
	}
	if got["sample"] != "1.2.0" {
		t.Fatalf("sample 未自动升级: %s", got["sample"])
	}
	if got["permplug"] != "1.1.0" {
		t.Fatalf("新增权限的插件不应自动升级: %s", got["permplug"])
	}

	if err := m.db.Save(&model.Setting{Key: AutoUpdateSettingKey, Value: "false"}).Error; err != nil {
		t.Fatal(err)
	}
	if AutoUpdateEnabled(m.db) {
		t.Fatal("关闭后 AutoUpdateEnabled 仍为 true")
	}
	if n, err := m.AutoUpdatePlugins(context.Background()); err != nil || n != 0 {
		t.Fatalf("关闭后仍执行自动更新: n=%d err=%v", n, err)
	}
}

func TestParseGitHubRepo(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"owner/repo", "owner/repo", true},
		{"https://github.com/owner/repo", "owner/repo", true},
		{"https://github.com/owner/repo/releases/tag/v1.2.0", "owner/repo", true},
		{"https://github.com/owner/repo/archive/refs/tags/v1.2.0.zip", "owner/repo", true},
		{"https://evil.example/owner/repo", "", false},
		{"https://github.com/owner/../repo", "", false},
		{"", "", false},
	} {
		got, ok := parseGitHubRepo(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseGitHubRepo(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func mustReadFixture(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
