package httpapi

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"zjpanel/backend/internal/mcp"
)

// ===================== MCP 域级运维工具（v1.2） =====================
// 设计目标：把「一个动作一个工具」收敛为按域划分的 action 工具，让内置 Agent
// 能在一次工具表内完成日常运维（应用上线、站点/证书变更、主机接入、防火墙、备份恢复等）。
// 旧工具仍保留在 /mcp 供外部客户端兼容，但标记 Legacy 后不再注入内置 Agent。

// mcpDomainAction 域工具的一个动作定义（同时用于注册 ActionSpec 与生成描述）。
type mcpDomainAction struct {
	Name  string
	Desc  string
	Mut   bool
	Dest  bool
	Long  bool
	Scope string // 可选覆盖：read/write/admin（如证书私钥读取需 admin）
}

// mcpDomainTool 注册一个域级 action 工具。
func (s *Server) regDomainTool(name, category, summary string, props map[string]any, acts []mcpDomainAction,
	h func(action string, args map[string]any) (string, error)) {
	actions := make(map[string]mcp.ActionSpec, len(acts))
	names := make([]string, 0, len(acts))
	var b strings.Builder
	b.WriteString(summary)
	b.WriteString("。动作（必须传 action）：")
	for i, a := range acts {
		if i > 0 {
			b.WriteString("；")
		}
		b.WriteString(a.Name)
		if a.Desc != "" {
			b.WriteString("（")
			b.WriteString(a.Desc)
			b.WriteString("）")
		}
		names = append(names, a.Name)
		spec := mcp.ActionSpec{Mutating: a.Mut, Destructive: a.Dest, LongRunning: a.Long, Desc: a.Desc}
		switch {
		case a.Dest:
			spec.Scope = "admin"
		case a.Scope != "":
			spec.Scope = a.Scope
		case a.Mut:
			spec.Scope = "write"
		default:
			spec.Scope = "read"
		}
		actions[a.Name] = spec
	}
	if props == nil {
		props = map[string]any{}
	}
	props["action"] = map[string]any{
		"type":        "string",
		"enum":        names,
		"description": "动作名，见工具描述",
	}
	groupSummary := summary
	if category == "host" {
		groupSummary += "（精细主动防御策略/事件复核/处置隔离见 host_defense 组）"
	} else if category == "firewall" {
		groupSummary += "（实时防护 WAF 精细策略与误报处置见 waf 组）"
	}
	groupLabels := map[string]string{
		"app": "应用运维", "site": "网站运维", "cert": "证书运维", "host": "主机运维",
		"firewall": "防火墙与安全", "backup": "备份恢复", "portforward": "端口转发", "mesh": "虚拟组网",
	}
	label := groupLabels[category]
	if label == "" {
		label = name
	}
	_ = s.MCPReg.Register(&mcp.Tool{
		Name:         name,
		Description:  b.String(),
		InputSchema:  map[string]any{"type": "object", "properties": props, "required": []string{"action"}},
		Owner:        "core",
		Category:     category,
		Group:        category,
		GroupLabel:   label,
		GroupSummary: groupSummary,
		Actions:      actions,
		Handler: func(args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			action = strings.TrimSpace(action)
			if action == "" {
				return "", fmt.Errorf("action 必填")
			}
			return h(action, args)
		},
	})
}

// markLegacyMCPTools 旧核心工具标记为 Legacy：/mcp 仍可用，内置 Agent 不再注入。
// 保留少量无域替代或 Agent 基础能力所需的工具（文件、通知、面板概览、指标、更新检查、插件管理）。
func (s *Server) markLegacyMCPTools() {
	keep := map[string]bool{
		"read_file": true, "write_file": true, "edit_file": true,
		"panel_info": true, "panel_notify": true, "get_metrics": true, "update_check": true,
		// 插件管理没有域级替代工具：这是用户明确要求的「通用插件 MCP」，必须对 AI 运维可见。
		"plugin_manage": true,
	}
	// 组收纳元工具必须对内置 Agent 常驻可见，不能被 Legacy 过滤掉。
	for _, name := range mcp.MetaToolNames() {
		keep[name] = true
	}
	for _, t := range s.MCPReg.List() {
		if t.Owner != "core" || keep[t.Name] {
			continue
		}
		t.Legacy = true
	}
}

// mcpJSON 域工具统一返回紧凑 JSON。
func mcpJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// mcpDecode 把工具参数按 JSON 标签解码到目标结构（忽略未知字段）。
func mcpDecode(args map[string]any, dst any) error {
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func mcpStr(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func mcpUint(args map[string]any, key string) uint {
	return uint(numOf(args[key]))
}

func mcpInt(args map[string]any, key string) int {
	return int(numOf(args[key]))
}

// mcpUints 读取数字 ID 数组（兼容 []any / []float64 / []int 与逗号分隔字符串）。
func mcpUints(args map[string]any, key string) []uint {
	var out []uint
	add := func(n float64) {
		if n > 0 {
			out = append(out, uint(n))
		}
	}
	switch v := args[key].(type) {
	case []any:
		for _, x := range v {
			add(numOf(x))
		}
	case []float64:
		for _, x := range v {
			add(x)
		}
	case []int:
		for _, x := range v {
			if x > 0 {
				out = append(out, uint(x))
			}
		}
	case float64:
		add(v)
	case string:
		for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
				add(float64(n))
			}
		}
	}
	return out
}

// mcpStrings 兼容数组或逗号/空白分隔字符串。
func mcpStrings(args map[string]any, key string) []string {
	switch v := args[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if str, ok := x.(string); ok && strings.TrimSpace(str) != "" {
				out = append(out, strings.TrimSpace(str))
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return strings.FieldsFunc(v, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n'
		})
	}
	return nil
}
