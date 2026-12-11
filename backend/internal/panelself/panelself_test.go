package panelself

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

func testScope() *Scope {
	return &Scope{
		Containerized:  true,
		NetworkMode:    "host",
		LoopbackIsHost: true,
		Detection:      "test",
		Addrs:          []string{"127.0.0.1", "::1", "192.168.1.10", "10.0.0.5", "172.17.0.1"},
	}
}

func TestNormalizeIP(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1":   "127.0.0.1",
		" ::1 ":       "::1",
		"[::1]":       "::1",
		"192.168.1.1": "192.168.1.1",
		"example.com": "",
		"1.2.3.4:80":  "",
		"":            "",
	}
	for in, want := range cases {
		if got := normalizeIP(in); got != want {
			t.Errorf("normalizeIP(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseContainerID(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, text := range []string{
		"12:devices:/docker/" + id,
		"0::/system.slice/docker-" + id + ".scope",
		"0::/kubepods/burstable/pod123/" + id,
	} {
		if got := parseContainerID(text); got != id {
			t.Errorf("parseContainerID(%q) = %q, want %q", text, got, id)
		}
	}
	if got := parseContainerID("0::/"); got != "" {
		t.Errorf("无 ID 时应返回空，实际 %q", got)
	}
}

func TestScopeHasAddrIgnoresHostnames(t *testing.T) {
	s := testScope()
	if !s.HasAddr("192.168.1.10") {
		t.Error("应命中宿主机地址")
	}
	if s.HasAddr("192.168.1.11") {
		t.Error("不应命中未知地址")
	}
	if s.HasAddr("example.com") {
		t.Error("域名不应在 HasAddr 里解析")
	}
}

func TestEffectiveOnPanelHost(t *testing.T) {
	s := testScope()
	cases := []struct {
		name string
		host model.SshHost
		want bool
	}{
		{"内置本机恒真", model.SshHost{Local: true, Host: "127.0.0.1"}, true},
		{"地址命中", model.SshHost{Host: "192.168.1.10"}, true},
		{"地址未命中", model.SshHost{Host: "192.168.1.99"}, false},
		{"Agent 上报地址命中", model.SshHost{Host: "10.1.1.1", NetAddrs: "10.0.0.5,172.17.0.2"}, true},
		{"Agent 上报地址未命中", model.SshHost{Host: "10.1.1.1", NetAddrs: "172.17.0.2"}, false},
		// 每台装了 Docker 的机器都有 172.17.0.1，不能据此认定同一台机器。
		{"Agent 上报 docker0 不算同机", model.SshHost{Host: "10.1.1.1", NetAddrs: "172.17.0.1"}, false},
		// 所有 Agent 都会上报 127.0.0.1，面板自己也有。
		{"Agent 上报回环不算同机", model.SshHost{Host: "10.1.1.1", NetAddrs: "127.0.0.1"}, false},
		// 组网虚拟地址不参与同机判定。
		{"Agent 上报组网地址不算同机", model.SshHost{Host: "10.1.1.1", NetAddrs: "10.10.0.5"}, false},
		{"人工强制是", model.SshHost{Host: "203.0.113.9", PanelHostOverride: 1}, true},
		{"人工强制否优先于自动命中", model.SshHost{Host: "192.168.1.10", PanelHostOverride: -1}, false},
	}
	for _, c := range cases {
		if got := EffectiveOnPanelHost(&c.host, s); got != c.want {
			t.Errorf("%s: EffectiveOnPanelHost = %v, want %v", c.name, got, c.want)
		}
	}
	if EffectiveOnPanelHost(nil, s) {
		t.Error("nil 主机应为 false")
	}
}

func TestBrowserReachableRequiresHostLoopback(t *testing.T) {
	h := &model.SshHost{Host: "192.168.1.10"}
	if !BrowserReachable(h, testScope()) {
		t.Error("host 网络下应可直达")
	}
	bridge := testScope()
	bridge.LoopbackIsHost = false
	if BrowserReachable(h, bridge) {
		t.Error("容器自带网络时回环不是宿主机，不应判为可直达")
	}
}

func newTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.SshHost{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestRecomputeOnlyWritesChanges(t *testing.T) {
	db := newTestDB(t)
	local := model.SshHost{Name: "本机", Host: "127.0.0.1", Local: true}
	same := model.SshHost{Name: "host-box", Host: "192.168.1.10"}
	remote := model.SshHost{Name: "remote", Host: "203.0.113.9"}
	for _, h := range []*model.SshHost{&local, &same, &remote} {
		if err := db.Create(h).Error; err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	if err := Recompute(db, testScope()); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	for _, c := range []struct {
		id   uint
		want bool
	}{{local.ID, true}, {same.ID, true}, {remote.ID, false}} {
		var got model.SshHost
		if err := db.First(&got, c.id).Error; err != nil {
			t.Fatalf("reload: %v", err)
		}
		if got.OnPanelHost != c.want {
			t.Errorf("host %d on_panel_host = %v, want %v", c.id, got.OnPanelHost, c.want)
		}
	}
	// 结论未变时再跑一次不应报错（内部跳过 UPDATE）。
	if err := Recompute(db, testScope()); err != nil {
		t.Fatalf("recompute again: %v", err)
	}
}
