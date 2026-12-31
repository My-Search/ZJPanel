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

// 使用真实工厂确认内置插件在进程内与 worker 两种加载方式下都只注册规范工具名。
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
		for _, name := range []string{"dbadmin_query", "webhooks_list", "webhooks_trigger", "cronjobs_list", "cronjobs_run"} {
			if m.mcp.Get(name) == nil {
				t.Fatalf("missing tool %s", name)
			}
		}
		for _, old := range []string{"dbadmin_list_connections", "webhooks_list_webhooks", "cronjobs_cronjobs_list"} {
			if m.mcp.Get(old) != nil {
				t.Fatalf("legacy alias must not exist: %s", old)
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
