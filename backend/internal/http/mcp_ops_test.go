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
		if tool.Group == "" || tool.GroupLabel == "" || tool.GroupSummary == "" {
			t.Fatalf("大型域工具应配置收纳组 Group/Label/Summary: %s", name)
		}
	}

	// 旧版按名直调工具已整体移除，避免与域工具形成两套并行入口。
	for _, name := range []string{
		"list_sites", "create_proxy_site", "toggle_site", "nginx_test_reload",
		"list_containers", "container_action", "container_recent_logs",
		"list_cert_tasks", "run_cert_task", "compose_projects", "compose_action",
		"host_list", "host_metrics", "host_events", "host_check",
		"host_firewall_status", "host_ban_ip", "host_unban_ip",
		"list_port_forwards", "create_port_forward", "toggle_port_forward", "delete_port_forward",
		"security_overview", "security_events", "security_block_ip", "security_unblock_ip",
		"waf_stats", "waf_recent_hits",
		"backup_items", "backup_list", "backup_create", "backup_status", "backup_schedule",
	} {
		if s.MCPReg.Get(name) != nil {
			t.Fatalf("旧工具应已移除: %s", name)
		}
	}

	for _, name := range []string{"read_file", "write_file", "edit_file", "panel_info", "panel_notify", "get_metrics", "update_check"} {
		if s.MCPReg.Get(name) == nil {
			t.Fatalf("常驻核心工具丢失: %s", name)
		}
	}
	for _, name := range mcp.MetaToolNames() {
		if s.MCPReg.Get(name) == nil {
			t.Fatalf("收纳元工具未注册: %s", name)
		}
	}
}
