package httpapi

import (
	"testing"

	"zjpanel/backend/internal/mcp"
)

func TestMCPDomainToolsRegistered(t *testing.T) {
	s := &Server{MCPReg: mcp.NewRegistry()}
	s.registerMCPTools()

	for _, name := range []string{
		"app_admin", "site_admin", "cert_admin", "host_admin",
		"firewall_admin", "backup_admin", "portforward_admin", "mesh_admin",
	} {
		tool := s.MCPReg.Get(name)
		if tool == nil {
			t.Fatalf("域工具未注册: %s", name)
		}
		if len(tool.Actions) == 0 {
			t.Fatalf("域工具没有 action: %s", name)
		}
		if tool.Legacy {
			t.Fatalf("新域工具不应标记 Legacy: %s", name)
		}
		if tool.Group == "" || tool.GroupLabel == "" || tool.GroupSummary == "" {
			t.Fatalf("大型域工具应配置收纳组 Group/Label/Summary: %s", name)
		}
	}

	// 旧工具保留 /mcp 兼容，但内置 Agent 不再注入。
	for _, name := range []string{"list_sites", "host_list", "list_cert_tasks", "backup_list"} {
		tool := s.MCPReg.Get(name)
		if tool == nil {
			t.Fatalf("旧工具丢失: %s", name)
		}
		if !tool.Legacy {
			t.Fatalf("旧工具应标记 Legacy: %s", name)
		}
	}
	if tool := s.MCPReg.Get("read_file"); tool == nil || tool.Legacy {
		t.Fatalf("read_file 应保留为非 Legacy")
	}
	// 组收纳元工具必须常驻且不能被 Legacy 过滤，否则内置 Agent 无法展开插件工具。
	for _, name := range mcp.MetaToolNames() {
		tool := s.MCPReg.Get(name)
		if tool == nil {
			t.Fatalf("收纳元工具未注册: %s", name)
		}
		if tool.Legacy {
			t.Fatalf("收纳元工具不应标记 Legacy: %s", name)
		}
	}
}
