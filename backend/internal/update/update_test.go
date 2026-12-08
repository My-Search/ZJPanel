package update

import (
	"runtime"
	"testing"
)

// 面板 tag 为 4 段版本（x.y.z.w），splitSemver 必须保留全部 4 位参与比较。
// 回归：0.1.8.0 与 0.1.8.1 曾因 SplitN 3 段被截断判等，检查更新永远"已是最新"。
func TestSemverLess(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"0.1.8.0", "0.1.8.1", true},   // 本次报告的 bug：第 4 位补丁号
		{"0.1.7.21", "0.1.8.0", true},  // 7.x → 8.0
		{"0.1.8.0", "0.1.8.0", false},  // 相同
		{"0.1.8.1", "0.1.8.1", false},  // 相同（更新后不再误报）
		{"0.1.8.1", "0.1.8.0", false},  // 本地比线上新
		{"0.1.8.0", "0.2.0.0", true},   // minor 变化
		{"0.1.8.0", "1.0.0.0", true},   // major 变化
		{"0.1.8.0", "0.1.9", true},     // 3 段 latest，缺段按 0：0.1.9.0 > 0.1.8.0
		{"0.1.10.0", "0.1.9.1", false}, // 逐段比较而非字典序
		{"dev", "0.1.8.0", true},       // dev 永远提示
	}
	for _, c := range cases {
		if got := semverLess(c.cur, c.latest); got != c.want {
			t.Errorf("semverLess(%q, %q) = %v, want %v", c.cur, c.latest, got, c.want)
		}
	}
}

func TestAssetName(t *testing.T) {
	want := "zjpanel-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	if got := assetName(); got != want {
		t.Errorf("assetName() = %q, want %q", got, want)
	}
}

func TestGithubRepo(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://api.github.com/repos/My-Search/ZJPanel/releases/latest", "My-Search/ZJPanel"},
		{"https://github.com/My-Search/ZJPanel/releases/latest", "My-Search/ZJPanel"},
		{"https://api.github.com/repos/My-Search/ZJPanel/releases/latest?per_page=1", "My-Search/ZJPanel"},
		{"https://example.com/manifest.json", ""},
	}
	for _, c := range cases {
		if got := githubRepo(c.in); got != c.want {
			t.Errorf("githubRepo(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestValidateBinary(t *testing.T) {
	elf := append([]byte("\x7fELF"), make([]byte, 5<<20)...)
	pe := append([]byte("MZ"), make([]byte, 5<<20)...)
	if err := validateBinary(elf); err != nil {
		t.Errorf("ELF 应通过: %v", err)
	}
	if err := validateBinary(pe); err != nil {
		t.Errorf("PE 应通过: %v", err)
	}
	if err := validateBinary([]byte("<html>404 Not Found</html>")); err == nil {
		t.Error("404 页面应被拒绝")
	}
	if err := validateBinary([]byte("\x7fELF")); err == nil {
		t.Error("过小内容应被拒绝")
	}
}

// 更新日志区间只含 (current, latest]：当前版本不重复列、晚于 latest 的稳定 tag 也不列。
func TestReleasesToChangelog(t *testing.T) {
	rels := []githubRelease{
		{TagName: "v1.6.13", Name: "v1.6.13 Draft", Draft: true},
		{TagName: "v1.6.12", Name: "v1.6.12 RC", Prerelease: true},
		{TagName: "v1.7.0", Name: "v1.7.0 提前发", Body: "newer than latest"},
		{TagName: "v1.6.11", Name: "v1.6.11", Body: "b11", HTMLURL: "u11", PublishedAt: "2026-12-08T00:00:00Z"},
		{TagName: "v1.6.10", Name: "v1.6.10", Body: "b10", HTMLURL: "u10"},
		{TagName: "v1.6.9", Name: "v1.6.9", Body: "b9"}, // 当前版本
		{TagName: "v1.6.8", Name: "v1.6.8", Body: "b8"},
		{TagName: "nightly", Body: "非法 tag"},
	}
	got := releasesToChangelog(rels, "1.6.9", "1.6.11", false)
	if len(got) != 2 || got[0].Version != "1.6.11" || got[1].Version != "1.6.10" {
		t.Fatalf("区间日志 = %#v, want [1.6.11 1.6.10]", got)
	}
	if got[0].URL != "u11" || got[0].Notes != "b11" || got[0].Date == "" {
		t.Errorf("Release 字段映射不完整: %#v", got[0])
	}

	// dev 构建无法界定起点：只展示最新版说明
	dev := releasesToChangelog(rels, "0.1.0-dev", "1.6.11", true)
	if len(dev) != 1 || dev[0].Version != "1.6.11" {
		t.Errorf("dev 日志 = %#v, want 仅 1.6.11", dev)
	}
}

func TestFilterChangelog(t *testing.T) {
	items := []ChangelogEntry{
		{Version: "v1.7.0", Notes: "newer"},
		{Version: "v1.6.11", Notes: "b11"},
		{Version: "v1.6.10", Notes: "b10"},
		{Version: "v1.6.9", Notes: "current"},
		{Version: "", Notes: "无版本"},
	}
	got := filterChangelog(items, "1.6.9", "1.6.11")
	if len(got) != 2 || got[0].Version != "1.6.11" || got[1].Version != "1.6.10" {
		t.Fatalf("自定义清单区间日志 = %#v", got)
	}
	if got := filterChangelog(items, "0.0.0-dev", "1.6.11"); len(got) != 1 || got[0].Version != "1.6.11" {
		t.Errorf("dev 自定义清单日志 = %#v", got)
	}
}

func TestParseManifestChangelog(t *testing.T) {
	items := []any{
		map[string]any{"version": "v1.6.11", "body": "正文", "publishedAt": "2026-12-08", "url": "https://example.com"},
		map[string]any{"version": "", "notes": "忽略"},
		"非法项",
	}
	got := parseManifestChangelog(items)
	if len(got) != 1 || got[0].Version != "1.6.11" || got[0].Notes != "正文" || got[0].Date != "2026-12-08" {
		t.Errorf("parseManifestChangelog = %#v", got)
	}
}

func TestIsDevVersion(t *testing.T) {
	for _, v := range []string{"0.0.0", "0.0.0.1", "1.2.3-dev", "dev"} {
		if !isDevVersion(v) {
			t.Errorf("isDevVersion(%q) = false", v)
		}
	}
	for _, v := range []string{"1.6.11", ""} {
		if isDevVersion(v) {
			t.Errorf("isDevVersion(%q) = true", v)
		}
	}
}

func TestSplitSemver(t *testing.T) {
	if got := splitSemver("0.1.8.1"); got != [4]int{0, 1, 8, 1} {
		t.Errorf("splitSemver(0.1.8.1) = %v, want [0 1 8 1]", got)
	}
	if got := splitSemver("v1.8"); got != [4]int{1, 8, 0, 0} {
		t.Errorf("splitSemver(v1.8) = %v, want [1 8 0 0]", got)
	}
	if got := splitSemver("0.1.8.0-rc1"); got != [4]int{0, 1, 8, 0} {
		t.Errorf("splitSemver(0.1.8.0-rc1) = %v, want [0 1 8 0]", got) // 非数字后缀截断
	}
}
