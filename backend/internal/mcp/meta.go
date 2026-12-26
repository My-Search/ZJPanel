package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	"zjpanel/backend/internal/i18n"
)

// 统一元工具：插件工具按组收纳后，模型只通过这两个工具发现并调用。
// 二者均为核心工具（Group 为空），始终出现在 tools/list 中。
const (
	ExpandToolsName = "expand_tools"
	CallToolName    = "call_tool"
)

// MetaToolNames 返回元工具名，供 Legacy 标记等白名单逻辑复用。
func MetaToolNames() []string {
	return []string{ExpandToolsName, CallToolName}
}

// RegisterMetaTools 把 expand_tools / call_tool 注册到聚合注册表。
// call_tool 依赖 Nested 元数据由分发器解析目标工具；普通 Handler 永远不会被调用。
func RegisterMetaTools(reg *Registry) {
	_ = reg.Register(&Tool{
		Name: ExpandToolsName,
		Description: "展开插件工具组：group=plugin:<插件ID> 返回组内工具的名称、说明与输入 schema。" +
			"核心工具已直接出现在 tools/list 中，可直接调用，无需展开；没有插件工具时不要调用本工具。" +
			"group 省略时仅列出当前已启用的插件组（group=core/all 仍兼容显式展开）。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"group": map[string]any{
					"type":        "string",
					"description": "插件组 key（plugin:<插件ID>）；省略则列出当前已启用的插件组。core/all 仅用于兼容显式展开",
				},
			},
			"additionalProperties": false,
		},
		Handler: func(args map[string]any) (string, error) {
			return expandToolsHandler(reg, args)
		},
		Owner:    "core",
		Category: "mcp",
	})

	_ = reg.Register(&Tool{
		Name: CallToolName,
		Description: "调用经 expand_tools 展开的插件工具（plugin:* 收纳组）。" +
			"name 为插件工具完整名（如 cloudflare_create_dns_record），arguments 为参数对象。" +
			"核心工具已直接出现在 tools/list 中，请直接调用，不要经 call_tool 中转。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{
					"type":        "string",
					"description": "插件工具名（先用 expand_tools 取得定义）；核心工具直接调用，无需传到这里",
				},
				"arguments": map[string]any{
					"type":        "object",
					"description": "目标工具参数对象，可省略",
				},
			},
			"required":             []string{"name"},
			"additionalProperties": false,
		},
		Owner:    "core",
		Category: "mcp",
		Nested:   &NestedSpec{NameArg: "name", ArgsArg: "arguments"},
		Handler: func(args map[string]any) (string, error) {
			return "", fmt.Errorf("%s 只能由分发器解析目标工具后执行", CallToolName)
		},
	})
}

// ResolveNested 解析 call_tool 的目标工具与内层参数（Server 与内置 Agent 共用）。
// 任何已注册工具都可经统一入口调用，便于外部客户端把 expand_tools 的结果统一交给 call_tool。
func ResolveNested(reg *Registry, args map[string]any) (*Tool, map[string]any, error) {
	if reg == nil {
		return nil, nil, fmt.Errorf("MCP 注册表未就绪")
	}
	spec := &NestedSpec{NameArg: "name", ArgsArg: "arguments"}
	if ct := reg.Get(CallToolName); ct != nil && ct.Nested != nil {
		spec = ct.Nested
	}
	name, _ := args[spec.NameArg].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil, fmt.Errorf("缺少 %s 参数（要调用的工具名）", spec.NameArg)
	}
	inner := map[string]any{}
	if v, ok := args[spec.ArgsArg]; ok && v != nil {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("%s 必须是 JSON 对象", spec.ArgsArg)
		}
		inner = m
	}
	t, resolved := reg.Resolve(name, inner)
	if t == nil {
		return nil, nil, fmt.Errorf("工具不存在: %s（核心工具见 tools/list；插件工具先调用 %s 展开）", name, ExpandToolsName)
	}
	if t.Nested != nil {
		return nil, nil, fmt.Errorf("不支持嵌套调用 %s", name)
	}
	return t, resolved, nil
}

// expandToolsHandler 处理 expand_tools：
// group 省略返回组清单；group=all 返回全部工具定义；否则返回指定组（core 或 plugin:<id>）的工具定义。
func expandToolsHandler(reg *Registry, args map[string]any) (string, error) {
	loc := i18n.LastSeen()
	group, _ := args["group"].(string)
	group = strings.TrimSpace(group)
	if group == "" {
		groups := reg.GroupsLocalized(loc)
		hint := "Use expand_tools({group:\"plugin:<plugin ID>\"}) for a plugin group, then call_tool. Core tools are already visible in tools/list and need no expansion."
		if len(groups) == 0 {
			hint = "No plugin tool groups are enabled; core tools are already visible in tools/list and need no expansion."
		}
		return jsonText(map[string]any{
			"ok":     true,
			"groups": groups,
			// 这些提示词发给模型，不随用户界面语言抖动；MCP 协议面统一英文最稳。
			"hint": hint,
		}), nil
	}
	var tools []*Tool
	label, summary := "", ""
	if group == "all" {
		tools = reg.ListLocalized(loc)
		label = "All tools"
		summary = "All registered core and plugin tools"
	} else if group == "core" {
		tools = reg.CoreToolsLocalized(loc)
		label, summary = groupMeta(reg, group, loc)
	} else {
		tools = reg.GroupToolsLocalized(group, loc)
		if len(tools) == 0 {
			return jsonText(map[string]any{
				"ok":     false,
				"error":  "Unknown tool group: " + group,
				"groups": reg.GroupsLocalized(loc),
				"hint":   "group must be a plugin group key from groups (e.g. plugin:cloudflare); core tools are already in tools/list. group=\"core\" / \"all\" remain accepted only for explicit expansion.",
			}), nil
		}
		label, summary = groupMeta(reg, group, loc)
	}
	manifests := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		manifests = append(manifests, toolManifest(t))
	}
	return jsonText(map[string]any{
		"ok":        true,
		"group":     group,
		"label":     label,
		"summary":   summary,
		"toolCount": len(manifests),
		"tools":     manifests,
		"hint":      "Tool definitions returned. Next, call call_tool({name:\"<tool name>\",arguments:{...}}) or invoke the tool directly.",
	}), nil
}

func groupMeta(reg *Registry, group string, loc i18n.Locale) (string, string) {
	for _, g := range reg.AllGroupsLocalized(loc) {
		if g.Key == group {
			return g.Label, g.Summary
		}
	}
	return "", ""
}

func toolManifest(t *Tool) map[string]any {
	schema := t.InputSchema
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	m := map[string]any{
		"name":        t.Name,
		"description": t.Description,
		"inputSchema": schema,
		"mutating":    t.Mutating || !t.IsReadOnly(),
		"destructive": t.HasDestructive(),
	}
	if len(t.Actions) > 0 {
		m["actions"] = t.Actions
	}
	return m
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
