package opsagent

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

func TestSearchRefsAndResolveContext(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}

	proj := model.ComposeProject{
		Name: "Agent2API", Dir: "/opt/Agent2API", Imported: true,
		Services: `[{"name":"web","image":"nginx:alpine","ports":["8080:80"]},{"name":"db","image":"postgres:16"}]`,
		Files:    `[{"file":"docker-compose.yml","primary":true}]`,
	}
	if err := db.Create(&proj).Error; err != nil {
		t.Fatal(err)
	}
	site := model.Site{Domain: "api.example.com", Type: "proxy", Upstream: "127.0.0.1:8080", SSL: true, ComposeProjectID: &proj.ID}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	host := model.SshHost{Name: "web-01", Host: "203.0.113.5", Port: 22, AgentStatus: "online"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}

	res := s.SearchRefs("agent", 5)
	if len(res.Apps) != 1 || res.Apps[0].Label != "Agent2API" || res.Apps[0].Kind != "app" {
		t.Fatalf("应用搜索不符: %+v", res.Apps)
	}
	if got := s.SearchRefs("api.", 5); len(got.Sites) != 1 || got.Sites[0].Label != "api.example.com" {
		t.Fatalf("网站搜索不符: %+v", got.Sites)
	}
	if got := s.SearchRefs("203.0.113", 5); len(got.Hosts) != 1 || got.Hosts[0].Label != "web-01" {
		t.Fatalf("主机搜索不符: %+v", got.Hosts)
	}

	clean, ctx := s.ResolveReferences([]model.OpsAgentRef{
		{Kind: "app", ID: proj.ID, Label: "旧标签"},
		{Kind: "site", ID: site.ID},
		{Kind: "host", ID: host.ID},
		{Kind: "app", ID: proj.ID}, // 重复项应去重
	})
	if len(clean) != 3 {
		t.Fatalf("引用应去重为 3 个，实际 %d: %+v", len(clean), clean)
	}
	if clean[0].Label != "Agent2API" {
		t.Fatalf("应用标签应以服务端事实为准，实际 %q", clean[0].Label)
	}
	for _, want := range []string{"<referenced_resources", "Agent2API", "api.example.com", "web-01", "hostId=" + itoa(host.ID)} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("上下文缺少 %q:\n%s", want, ctx)
		}
	}
}

func TestNormalizeRefsLimitsAndDropsInvalid(t *testing.T) {
	refs := []model.OpsAgentRef{
		{Kind: "app", ID: 1},
		{Kind: "app", ID: 1},
		{Kind: "unknown", ID: 2},
		{Kind: "dir", HostID: 1, Path: "relative"},
		{Kind: "dir", HostID: 1, Path: "/opt/a/../b"},
		{Kind: "file", HostID: 1, Path: "/opt/a/../b/app.conf"},
		{Kind: "file", HostID: 0, Path: "/opt/app.conf"},
	}
	out := normalizeRefs(refs)
	if len(out) != 3 {
		t.Fatalf("应保留 3 个有效且去重后的引用，实际 %d: %+v", len(out), out)
	}
	if out[1].Path != "/opt/b" {
		t.Fatalf("目录路径应 clean，实际 %q", out[1].Path)
	}
	if out[2].Kind != "file" || out[2].Path != "/opt/b/app.conf" {
		t.Fatalf("文件引用应保留并 clean，实际 %+v", out[2])
	}
}

// 引用必须接受 Windows 盘符路径（Agent 主机文件选择器返回 C:\... 时不能被丢弃）。
func TestNormalizeRefsAcceptsWindowsDrivePath(t *testing.T) {
	out := normalizeRefs([]model.OpsAgentRef{
		{Kind: "file", HostID: 1, Path: `C:\Users\zhuangjie\app.conf`},
		{Kind: "dir", HostID: 1, Path: `D:\data\`},
	})
	if len(out) != 2 {
		t.Fatalf("应保留 2 个 Windows 路径引用，实际 %d: %+v", len(out), out)
	}
	if out[0].Path != `C:\Users\zhuangjie\app.conf` {
		t.Fatalf("文件路径应原样保留，实际 %q", out[0].Path)
	}
	if out[1].Path != `D:\data` {
		t.Fatalf("目录路径应只去尾部反斜杠，实际 %q", out[1].Path)
	}
}

func TestSplitRefPath(t *testing.T) {
	cases := []struct{ in, parent, base string }{
		{`C:\Users\z\a.conf`, `C:\Users\z`, "a.conf"},
		{`D:\a.conf`, `D:\`, "a.conf"},
		{"/opt/app/a.conf", "/opt/app", "a.conf"},
		{"/a.conf", "/", "a.conf"},
	}
	for _, c := range cases {
		parent, base := splitRefPath(c.in)
		if parent != c.parent || base != c.base {
			t.Fatalf("splitRefPath(%q) = %q, %q；应为 %q, %q", c.in, parent, base, c.parent, c.base)
		}
	}
}

// unixAbsTemp 返回以 / 开头的临时目录：引用路径契约是 Unix 绝对路径（远程主机同样语义）。
// Windows 下把 C:\... 转成 /... 并切到该盘根目录，保证 os.Stat 解析到同一位置。
func unixAbsTemp(t *testing.T) string {
	t.Helper()
	p := filepath.ToSlash(t.TempDir())
	if runtime.GOOS == "windows" {
		if vol := filepath.VolumeName(p); vol != "" {
			t.Chdir(vol + `\`)
			p = strings.TrimPrefix(p, vol)
		}
	}
	if !strings.HasPrefix(p, "/") {
		t.Fatalf("临时目录无法转成 Unix 绝对路径: %q", p)
	}
	return p
}

func TestListRefDirsListsFilesAndDirs(t *testing.T) {
	dir := unixAbsTemp(t)
	native := filepath.FromSlash(dir)
	if err := os.MkdirAll(filepath.Join(native, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(native, "app.conf"), []byte("server {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	db := testDB(t)
	host := model.SshHost{Name: "本机", Host: "127.0.0.1", Port: 22, Local: true}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}

	list, err := s.ListRefDirs(host.ID, dir+"/", 50)
	if err != nil {
		t.Fatalf("浏览目录失败: %v", err)
	}
	if !list.Exact || list.IsFile || list.HostName != "本机" {
		t.Fatalf("目录浏览结果标记不符: %+v", list)
	}
	seen := map[string]bool{}
	for _, e := range list.Entries {
		seen[e.Name] = true
		if e.IsDir != (e.Name == "logs") {
			t.Fatalf("条目类型不符: %+v", e)
		}
	}
	if !seen["logs"] || !seen["app.conf"] {
		t.Fatalf("浏览结果应同时包含目录与文件: %+v", list.Entries)
	}

	prefix, err := s.ListRefDirs(host.ID, dir+"/ap", 50)
	if err != nil {
		t.Fatalf("前缀补全失败: %v", err)
	}
	if prefix.Exact || len(prefix.Entries) != 1 || prefix.Entries[0].Name != "app.conf" || prefix.Entries[0].IsDir {
		t.Fatalf("前缀补全应返回 app.conf 文件: %+v", prefix)
	}

	file, err := s.ListRefDirs(host.ID, path.Join(dir, "app.conf"), 50)
	if err != nil {
		t.Fatalf("文件路径探测失败: %v", err)
	}
	if !file.IsFile || file.FileSize != int64(len("server {}\n")) || len(file.Entries) != 0 {
		t.Fatalf("文件路径应回传文件自身信息: %+v", file)
	}
}

func TestResolveFileRef(t *testing.T) {
	dir := unixAbsTemp(t)
	p := path.Join(dir, "nginx.conf")
	if err := os.WriteFile(filepath.FromSlash(p), []byte("server {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	db := testDB(t)
	host := model.SshHost{Name: "本机", Host: "127.0.0.1", Port: 22, Local: true}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}

	clean, ctx := s.ResolveReferences([]model.OpsAgentRef{{Kind: "file", HostID: host.ID, Path: p}})
	if len(clean) != 1 || clean[0].Kind != "file" || clean[0].Path != p {
		t.Fatalf("文件引用未保留: %+v", clean)
	}
	for _, want := range []string{"<referenced_resources", "nginx.conf", "文本", "read_file", "hostId=" + itoa(host.ID)} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("文件上下文缺少 %q:\n%s", want, ctx)
		}
	}
}

func TestFileKindHint(t *testing.T) {
	if got := fileKindHint("/opt/a.PNG"); !strings.Contains(got, "图片") {
		t.Fatalf(".PNG 应识别为图片，实际 %q", got)
	}
	if got := fileKindHint("/opt/a.yaml"); !strings.Contains(got, "文本") {
		t.Fatalf(".yaml 应识别为文本，实际 %q", got)
	}
}

func itoa(v uint) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}
