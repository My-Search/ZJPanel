package mcp

import (
	"fmt"
	"sort"
	"strings"
)

// GroupInfo 收纳组摘要（由 Registry 实时派生，不落库、不维护展开状态）。
// 插件启用即注册组、停用即整体移除，因此组清单永远是当前真实能力。
type GroupInfo struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Summary   string `json:"summary"`
	ToolCount int    `json:"toolCount"`
}

// Groups 返回当前全部收纳组（按 key 排序，保证提示词/tools 输出稳定）。
func (r *Registry) Groups() []GroupInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	byKey := map[string]*GroupInfo{}
	for _, t := range r.tools {
		if t.Group == "" {
			continue
		}
		g := byKey[t.Group]
		if g == nil {
			g = &GroupInfo{Key: t.Group}
			byKey[t.Group] = g
		}
		if g.Label == "" && t.GroupLabel != "" {
			g.Label = t.GroupLabel
		}
		if g.Summary == "" && t.GroupSummary != "" {
			g.Summary = t.GroupSummary
		}
		g.ToolCount++
	}
	out := make([]GroupInfo, 0, len(byKey))
	for _, g := range byKey {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// GroupTools 返回某组内全部工具（按工具名排序）。
func (r *Registry) GroupTools(group string) []*Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Tool, 0)
	for _, t := range r.tools {
		if t.Group == group {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// CoreTools 返回核心工具（Group 为空）：用于 expand_tools({group:"core"})。
func (r *Registry) CoreTools() []*Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Tool, 0)
	for _, t := range r.tools {
		if t.Group == "" {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// VisibleTools 返回 /mcp tools/list 应暴露的工具：核心工具（Group 为空）恒可见；
// 组内工具默认收纳，只能经 expand_tools 取得定义后由 call_tool 调用。
func (r *Registry) VisibleTools() []*Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Tool, 0, len(r.tools))
	for _, t := range r.tools {
		if t.Group == "" {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// BuildGroupPrompt 生成「插件工具默认收纳」说明段（内置 Agent 系统提示词用）。
// 仅在存在插件组时生成；核心工具已在工具列表中，不引导额外展开。
func BuildGroupPrompt(reg *Registry) string {
	if reg == nil {
		return ""
	}
	groups := reg.Groups()
	if len(groups) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## 收纳工具组（默认收起，按需展开）\n")
	b.WriteString("核心工具已直接出现在工具列表中，可直接调用。以下收纳组（插件组或系统功能组）需要先展开取定义：\n")
	b.WriteString("1. 需要该组能力时，调用 expand_tools({ group: \"<下方组 key，如 plugin:<插件ID> 或 waf>\" }) 取得组内全部工具的名称、说明与参数 schema；\n")
	b.WriteString("2. 再用 call_tool({ name: \"<完整工具名>\", arguments: {...} }) 调用。\n")
	b.WriteString("当前收纳组：\n")
	for _, g := range groups {
		label := g.Label
		if label == "" {
			label = g.Key
		}
		fmt.Fprintf(&b, "- %s：%s", g.Key, label)
		if s := oneLine(g.Summary, 120); s != "" {
			fmt.Fprintf(&b, " —— %s", s)
		}
		fmt.Fprintf(&b, "（%d 个工具）\n", g.ToolCount)
	}
	return strings.TrimRight(b.String(), "\n")
}

// oneLine 把插件描述压成一行并截断，避免长描述撑大提示词。
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if n <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}
