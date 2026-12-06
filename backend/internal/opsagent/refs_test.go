package opsagent

import (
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
	}
	out := normalizeRefs(refs)
	if len(out) != 2 {
		t.Fatalf("应保留 2 个有效且去重后的引用，实际 %d: %+v", len(out), out)
	}
	if out[1].Path != "/opt/b" {
		t.Fatalf("目录路径应 clean，实际 %q", out[1].Path)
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
