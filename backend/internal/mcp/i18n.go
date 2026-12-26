package mcp

import (
	"strings"

	"zjpanel/backend/internal/i18n"
)

// localizeTool 返回按语言覆盖后的工具副本。
// 工具名/参数名是稳定协议，不翻译；只覆盖 description、action 说明与插件组标签。
func localizeTool(t *Tool, loc i18n.Locale) *Tool {
	if t == nil {
		return nil
	}
	cp := *t
	if v, ok := i18n.Lookup(loc, "mcp.tool."+t.Name+".description"); ok {
		cp.Description = v
	}
	if strings.HasPrefix(t.Group, "plugin:") {
		id := strings.TrimPrefix(t.Group, "plugin:")
		if v, ok := i18n.Lookup(loc, "plugin."+id+".name"); ok {
			cp.GroupLabel = v
		}
		if v, ok := i18n.Lookup(loc, "plugin."+id+".mcpToolsSummary"); ok {
			cp.GroupSummary = v
		}
	}
	if len(t.Actions) > 0 {
		actions := make(map[string]ActionSpec, len(t.Actions))
		for k, v := range t.Actions {
			if s, ok := i18n.Lookup(loc, "mcp.tool."+t.Name+".action."+k); ok {
				v.Desc = s
			}
			actions[k] = v
		}
		cp.Actions = actions
	}
	return &cp
}

// ListLocalized 返回本地化工具清单（管理 API 用）。
func (r *Registry) ListLocalized(loc i18n.Locale) []*Tool {
	raw := r.List()
	out := make([]*Tool, 0, len(raw))
	for _, t := range raw {
		out = append(out, localizeTool(t, loc))
	}
	return out
}

// VisibleToolsLocalized 返回本地化的 tools/list 可见工具。
func (r *Registry) VisibleToolsLocalized(loc i18n.Locale) []*Tool {
	raw := r.VisibleTools()
	out := make([]*Tool, 0, len(raw))
	for _, t := range raw {
		out = append(out, localizeTool(t, loc))
	}
	return out
}

// CoreToolsLocalized 返回本地化核心工具。
func (r *Registry) CoreToolsLocalized(loc i18n.Locale) []*Tool {
	raw := r.CoreTools()
	out := make([]*Tool, 0, len(raw))
	for _, t := range raw {
		out = append(out, localizeTool(t, loc))
	}
	return out
}

// GroupToolsLocalized 返回本地化组内工具。
func (r *Registry) GroupToolsLocalized(group string, loc i18n.Locale) []*Tool {
	raw := r.GroupTools(group)
	out := make([]*Tool, 0, len(raw))
	for _, t := range raw {
		out = append(out, localizeTool(t, loc))
	}
	return out
}

// GroupsLocalized 返回本地化收纳组摘要（插件名/摘要来自插件元数据目录）。
func (r *Registry) GroupsLocalized(loc i18n.Locale) []GroupInfo {
	raw := r.Groups()
	for i := range raw {
		if !strings.HasPrefix(raw[i].Key, "plugin:") {
			continue
		}
		id := strings.TrimPrefix(raw[i].Key, "plugin:")
		if v, ok := i18n.Lookup(loc, "plugin."+id+".name"); ok {
			raw[i].Label = v
		}
		if v, ok := i18n.Lookup(loc, "plugin."+id+".mcpToolsSummary"); ok {
			raw[i].Summary = v
		}
	}
	return raw
}

// AllGroupsLocalized 返回全部可展开组：core（核心工具）+ 各插件收纳组。
func (r *Registry) AllGroupsLocalized(loc i18n.Locale) []GroupInfo {
	core := GroupInfo{
		Key:     "core",
		Label:   i18n.T(loc, "mcp.prompt.core.label", nil),
		Summary: i18n.T(loc, "mcp.prompt.core.summary", nil),
	}
	for _, t := range r.List() {
		if t.Group == "" {
			core.ToolCount++
		}
	}
	groups := r.GroupsLocalized(loc)
	if core.ToolCount == 0 {
		return groups
	}
	return append([]GroupInfo{core}, groups...)
}

// BuildGroupPromptLocalized 生成指定语言的收纳组提示词（MCP initialize.instructions 用）。
// 只列出插件收纳组；没有启用的插件时返回空串，避免客户端在纯核心工具场景白调 expand_tools。
func BuildGroupPromptLocalized(reg *Registry, loc i18n.Locale) string {
	if reg == nil {
		return ""
	}
	groups := reg.GroupsLocalized(loc)
	if len(groups) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(i18n.T(loc, "mcp.prompt.heading", nil))
	b.WriteString(i18n.T(loc, "mcp.prompt.intro", nil))
	b.WriteString(i18n.T(loc, "mcp.prompt.step_expand", nil))
	b.WriteString(i18n.T(loc, "mcp.prompt.step_call", nil))
	b.WriteString(i18n.T(loc, "mcp.prompt.groups", nil))
	for _, g := range groups {
		label := g.Label
		if label == "" {
			label = g.Key
		}
		b.WriteString(i18n.T(loc, "mcp.prompt.group_line", map[string]any{
			"key": g.Key, "label": label, "summary": oneLine(g.Summary, 120), "count": g.ToolCount,
		}))
	}
	return strings.TrimRight(b.String(), "\n")
}
