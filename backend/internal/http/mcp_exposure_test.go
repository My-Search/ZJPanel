package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/opsagent"
)

// 会话交互专用的内置工具：只在面板内置运维 Agent 会话里有意义，外部 /mcp 不暴露。
var agentOnlyToolNames = []string{"todo_write", "ask_user"}

// 除会话交互专用工具外，内置运维 Agent 的全部内置能力都应注册进 /mcp 注册表，
// 由 opsagent 以无会话实现承接、外部 MCP 可直接展开与调用。
var externalBuiltinToolNames = []string{
	"memory_save", "memory_search", "memory_forget",
	"kb_search", "kb_read",
	"subagent", "subagent_list", "await", "cancel",
	"host_exec",
	"extmcp_list", "extmcp_import", "extmcp_remove", "extmcp_sync",
}

// mcpExposureRegistry 按生产装配顺序构造 /mcp 聚合注册表：
// registerMCPTools 末尾会注册元工具、注册域级 action 工具与功能组，
// 并把内置运维 Agent 能力的无会话入口注册进注册表（跳过 todo_write/ask_user）。
func mcpExposureRegistry(t *testing.T) *mcp.Registry {
	t.Helper()
	s := &Server{MCPReg: mcp.NewRegistry()}
	s.OpsAgent = opsagent.New(nil, nil, nil, nil, s.MCPReg, nil, nil, nil, t.TempDir())
	s.registerMCPTools()
	return s.MCPReg
}

func TestExternalMCPExposesBuiltinToolsExceptInteractiveOnes(t *testing.T) {
	reg := mcpExposureRegistry(t)

	// 1) 注册表本身（/api/mcp/tools 的数据源，也是 call_tool 解析目标的唯一来源）：
	//    只有 todo_write / ask_user 不在；其余内置能力全部注册且带 schema。
	for _, name := range agentOnlyToolNames {
		if reg.Get(name) != nil {
			t.Errorf("会话交互专用工具不应进入 /mcp 注册表: %s", name)
		}
	}
	for _, name := range externalBuiltinToolNames {
		tool := reg.Get(name)
		if tool == nil {
			t.Errorf("内置能力应作为可展开工具注册进 /mcp 注册表: %s", name)
			continue
		}
		if !tool.AgentBuiltin {
			t.Errorf("内置能力注册项应标记 AgentBuiltin（内置 Agent 不重复注入）: %s", name)
		}
		if tool.Description == "" || tool.InputSchema == nil {
			t.Errorf("内置能力注册项缺少描述或 schema: %s", name)
		}
	}

	// 2) tools/list：核心工具（域工具 + 基础工具 + 元工具）与内置能力都直接可见，
	//    会话交互专用工具不可见。
	visible := map[string]bool{}
	for _, tool := range reg.VisibleTools() {
		visible[tool.Name] = true
	}
	for _, name := range agentOnlyToolNames {
		if visible[name] {
			t.Errorf("tools/list 不应暴露会话交互专用工具: %s", name)
		}
	}
	for _, want := range append([]string{
		mcp.ExpandToolsName, mcp.CallToolName,
		"read_file", "write_file", "edit_file", "panel_info", "get_metrics",
	}, externalBuiltinToolNames...) {
		if !visible[want] {
			t.Errorf("外部 /mcp tools/list 缺少应可见工具: %s", want)
		}
	}
	for _, removed := range []string{"list_sites", "host_list", "waf_stats", "backup_schedule"} {
		if reg.Get(removed) != nil {
			t.Errorf("旧版直调工具应已移除: %s", removed)
		}
		if visible[removed] {
			t.Errorf("旧版直调工具不应再出现在 tools/list: %s", removed)
		}
	}
	for _, grouped := range []string{
		"app_admin", "site_admin", "cert_admin", "host_admin",
		"firewall_admin", "backup_admin", "portforward_admin", "mesh_admin",
	} {
		if visible[grouped] {
			t.Errorf("大型域工具应收纳进工具组，不应直接出现在 tools/list: %s", grouped)
		}
	}
	siteExpand, err := reg.Get(mcp.ExpandToolsName).Handler(map[string]any{"group": "site"})
	if err != nil || !strings.Contains(siteExpand, "site_admin") {
		t.Fatalf("expand_tools(site) 应返回 site_admin 定义: err=%v body=%s", err, siteExpand)
	}

	// 3) expand_tools(group=all) 的展开清单覆盖全部已注册工具：内置能力带 inputSchema，
	//    同样不含会话交互专用工具。
	raw, err := reg.Get(mcp.ExpandToolsName).Handler(map[string]any{"group": "all"})
	if err != nil {
		t.Fatalf("expand_tools(all) 失败: %v", err)
	}
	var detail struct {
		OK    bool `json:"ok"`
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(raw), &detail); err != nil || !detail.OK {
		t.Fatalf("expand_tools(all) 返回异常: err=%v body=%s", err, raw)
	}
	expanded := map[string]bool{}
	for _, tool := range detail.Tools {
		expanded[tool.Name] = true
		if tool.InputSchema == nil {
			t.Errorf("展开的工具定义缺少 inputSchema: %s", tool.Name)
		}
	}
	for _, name := range agentOnlyToolNames {
		if expanded[name] {
			t.Errorf("expand_tools(all) 不应列出会话交互专用工具: %s", name)
		}
	}
	for _, want := range append([]string{mcp.ExpandToolsName, mcp.CallToolName, "app_admin", "firewall_admin", "read_file", "panel_info"}, externalBuiltinToolNames...) {
		if !expanded[want] {
			t.Errorf("expand_tools(all) 缺少工具定义: %s", want)
		}
	}

	// 4) call_tool（ResolveNested）同样按名解析：内置能力可中转，会话交互专用工具不能。
	for _, name := range externalBuiltinToolNames {
		target, _, err := mcp.ResolveNested(reg, map[string]any{"name": name, "arguments": map[string]any{}})
		if err != nil || target == nil || target.Name != name {
			t.Errorf("call_tool 应能解析内置能力 %s: target=%+v err=%v", name, target, err)
		}
	}
	for _, name := range agentOnlyToolNames {
		if _, _, err := mcp.ResolveNested(reg, map[string]any{
			"name": name, "arguments": map[string]any{"todos": []any{}},
		}); err == nil {
			t.Errorf("call_tool 不应能解析会话交互专用工具 %s", name)
		}
	}
}
