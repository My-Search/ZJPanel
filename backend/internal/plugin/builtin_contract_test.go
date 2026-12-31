package plugin

import (
	"testing"

	"zjpanel/backend/plugins/browser"
	"zjpanel/backend/plugins/cloudflare"
	"zjpanel/backend/plugins/cronjobs"
	"zjpanel/backend/plugins/dbadmin"
	"zjpanel/backend/plugins/notifywebhook"
	"zjpanel/backend/plugins/webhooks"
	sdk "zjpanel/backend/sdk/plugin"
)

// 使用真实工厂而非复用测试替身，确认旧 SDK 声明、工具别名和自管调度器能跨代工作。
func TestBuiltinPluginContracts(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	factories := []func() sdk.Plugin{notifywebhook.New, webhooks.New, dbadmin.New, cronjobs.New, cloudflare.New, browser.New}
	for _, ctor := range factories {
		m.RegisterBuiltin(ctor)
	}
	for range 2 {
		for _, ctor := range factories {
			id := ctor().Meta().ID
			if err := m.Enable(id); err != nil {
				t.Fatalf("enable %s: %v", id, err)
			}
		}
		for _, alias := range []string{"dbadmin_list_connections", "webhooks_list_webhooks", "cronjobs_cronjobs_list"} {
			if m.mcp.Get(alias) == nil {
				t.Fatalf("missing alias %s", alias)
			}
		}
		for _, ctor := range factories {
			id := ctor().Meta().ID
			if err := m.Disable(id); err != nil {
				t.Fatalf("disable %s: %v", id, err)
			}
		}
		if len(m.mcp.List()) != 0 || len(m.MenuItems("")) != 1 {
			t.Fatal("停用后仍有内置工具或菜单残留")
		}
	}
}
