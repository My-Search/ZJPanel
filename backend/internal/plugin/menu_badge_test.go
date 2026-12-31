package plugin

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/bus"
	certdns "zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	sdk "zjpanel/backend/sdk/plugin"
)

// badgeTestPlugin 声明一个菜单项，用来验证 ctx.SetMenuBadge 的运行时角标。
type badgeTestPlugin struct{ ctx sdk.Context }

func (p *badgeTestPlugin) Meta() sdk.Meta {
	return sdk.Meta{ID: "badgetest", Name: "Badge Test", Version: "0.0.1",
		Menu: []sdk.Menu{{Title: "角标测试", Icon: "global", Path: "/"}}}
}
func (p *badgeTestPlugin) OnInit(ctx sdk.Context) error { p.ctx = ctx; return nil }
func (p *badgeTestPlugin) OnShutdown()                  {}

func newBadgeTestManager(t *testing.T) (*Manager, *badgeTestPlugin) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.PluginRecord{}, &model.PluginSetting{}, &model.PluginRevision{}, &model.PluginDiagnostic{}); err != nil {
		t.Fatal(err)
	}
	cfg := &pkg.Config{DataDir: t.TempDir(), AppDir: t.TempDir()}
	m := New(cfg, db, pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef")), bus.New(), mcp.NewRegistry(),
		certdns.NewDNSRegistry(), targets.NewTargetRegistry(),
		func(string, func()) any { return nil }, func(any) {})
	p := &badgeTestPlugin{}
	m.RegisterBuiltin(func() sdk.Plugin { return p })
	if err := m.Enable("badgetest"); err != nil {
		t.Fatalf("Enable 失败: %v", err)
	}
	return m, p
}

func badgeOf(t *testing.T, m *Manager) int {
	t.Helper()
	items := m.MenuItems("zh-CN")
	if len(items) != 1 {
		t.Fatalf("菜单项数量不符: %+v", items)
	}
	n, ok := items[0]["badge"].(int)
	if !ok {
		t.Fatalf("菜单项缺少整数 badge: %+v", items[0])
	}
	return n
}

func TestMenuBadgeLifecycle(t *testing.T) {
	m, p := newBadgeTestManager(t)
	if got := badgeOf(t, m); got != 0 {
		t.Fatalf("初始角标应为 0，实际 %d", got)
	}

	p.ctx.SetMenuBadge(3)
	if got := badgeOf(t, m); got != 3 {
		t.Fatalf("角标应为 3，实际 %d", got)
	}

	// 负数清除；超上限按 999 下发（前端再显示 99+）。
	p.ctx.SetMenuBadge(-5)
	if got := badgeOf(t, m); got != 0 {
		t.Fatalf("负数应清除角标，实际 %d", got)
	}
	p.ctx.SetMenuBadge(5000)
	if got := badgeOf(t, m); got != 999 {
		t.Fatalf("超上限应收敛到 999，实际 %d", got)
	}

	// 停用后 runtime 已回收：迟到的角标调用不应复活它，也不应影响菜单。
	if err := m.Disable("badgetest"); err != nil {
		t.Fatalf("Disable 失败: %v", err)
	}
	p.ctx.SetMenuBadge(7)
	if items := m.MenuItems("zh-CN"); len(items) != 0 {
		t.Fatalf("停用后不应有菜单项: %+v", items)
	}
}
