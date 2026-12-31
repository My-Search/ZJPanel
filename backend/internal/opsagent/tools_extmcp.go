package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/model"
)

// extManageTools 运维 Agent 管理外部 MCP 的内置工具。
// list 只读；import/remove/sync 为处置类（确认/自动模式才可见，后台会话默认禁用）。
func (s *Service) extManageTools(mode string, background bool) []agentTool {
	all := s.extManageAllTools()
	out := make([]agentTool, 0, len(all))
	for _, t := range all {
		if t.Mutating && mode == ModeObserve {
			continue
		}
		if t.Mutating && background {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (s *Service) extManageAllTools() []agentTool {
	return []agentTool{
		{
			Name:    "extmcp_list",
			Desc:    "查看面板外部 MCP 配置：Server 列表、传输类型、启用状态、同步时间、是否过期（超过 7 天未同步）、工具数、只读数与错误；密钥只显示是否已设置，不回显明文。",
			Schema:  map[string]any{"type": "object", "properties": map[string]any{}},
			Builtin: true, Source: "builtin",
		},
		{
			Name: "extmcp_import",
			Desc: "从 JSON 导入一个或多个外部 MCP Server（兼容 Claude/Cursor mcpServers、VS Code servers、url/command 裸对象）。已有 ID 默认跳过；stdio 型需要管理员先在设置页开启「允许 stdio」。注意：JSON 中的 Token/密钥会进入本次会话的工具参数记录，长期凭据建议由管理员在设置页填写。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"json":         map[string]any{"type": "string", "description": "MCP 配置 JSON 文本，如 {\"mcpServers\":{\"github\":{\"url\":\"https://...\",\"headers\":{\"Authorization\":\"Bearer ...\"}}}}"},
				"overwrite":    map[string]any{"type": "boolean", "description": "同 ID 时覆盖已有配置，默认 false 跳过"},
				"allowPrivate": map[string]any{"type": "boolean", "description": "允许导入的 URL 访问私网/回环地址，默认 false"},
			}, "required": []string{"json"}},
			Mutating: true, Builtin: true, Source: "builtin",
		},
		{
			Name: "extmcp_remove",
			Desc: "删除一个外部 MCP Server（配置、工具快照、客户端一起清理）。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "string", "description": "Server ID（来自 extmcp_list）"},
			}, "required": []string{"id"}},
			Mutating: true, Builtin: true, Source: "builtin",
		},
		{
			Name: "extmcp_sync",
			Desc: "重新拉取外部 MCP Server 的工具清单；id 省略时同步所有已启用的 Server。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "string", "description": "Server ID；省略=同步全部已启用 Server"},
			}},
			Mutating: true, Builtin: true, Source: "builtin",
		},
	}
}

// sessionAuditTag 审计明细里的调用来源标签：会话触发用 session=<id>；
// 无会话的外部 MCP 入口（sessionID=0）用 external=mcp 区分。
func sessionAuditTag(sessionID uint) string {
	if sessionID == 0 {
		return "external=mcp"
	}
	return fmt.Sprintf("session=%d", sessionID)
}

// toolExtMCPList 内置 Agent 会话入口：审计归属会话。
func (s *Service) toolExtMCPList(sess *model.OpsAgentSession) toolOutcome {
	return s.extMCPList(sessionAuditTag(sess.ID))
}

// extMCPList/toolExtMCPImport/toolExtMCPRemove/toolExtMCPSync 的实现不依赖会话：
// 内置 Agent 与外部 MCP 入口（auditTag=external=mcp）共用，区别只在审计标签。
func (s *Service) extMCPList(auditTag string) toolOutcome {
	if s.ext == nil {
		return toolOutcome{Text: "外部 MCP 未初始化"}
	}
	payload := map[string]any{
		"allowStdio": s.ext.AllowStdio(),
		"servers":    s.ext.View(),
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
	}
	s.audit("extmcp.list", fmt.Sprintf("%s servers=%d", auditTag, len(s.ext.View())))
	return toolOutcome{Text: string(b)}
}

func (s *Service) toolExtMCPImport(ctx context.Context, sess *model.OpsAgentSession, args map[string]any) toolOutcome {
	return s.extMCPImport(ctx, sessionAuditTag(sess.ID), args)
}

func (s *Service) extMCPImport(ctx context.Context, auditTag string, args map[string]any) toolOutcome {
	_ = ctx
	if s.ext == nil {
		return toolOutcome{Failed: true, Text: "错误: 外部 MCP 未初始化"}
	}
	raw, _ := args["json"].(string)
	if strings.TrimSpace(raw) == "" {
		if cfg, ok := args["config"]; ok {
			if b, err := json.Marshal(cfg); err == nil {
				raw = string(b)
			}
		}
	}
	if strings.TrimSpace(raw) == "" {
		return toolOutcome{Failed: true, Text: "错误: 缺少 json 配置"}
	}
	if len(raw) > 256*1024 {
		return toolOutcome{Failed: true, Text: "错误: JSON 配置超过 256KB 上限"}
	}
	overwrite, _ := args["overwrite"].(bool)
	allowPrivate, _ := args["allowPrivate"].(bool)
	res, err := s.ext.ImportJSON(raw, extmcp.ImportOptions{Overwrite: overwrite, AllowPrivate: allowPrivate})
	if err != nil {
		s.audit("extmcp.import", fmt.Sprintf("%s error=%s", auditTag, trunc(err.Error(), 200)))
		return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
	}
	s.audit("extmcp.import", fmt.Sprintf("%s added=%v updated=%v skipped=%v", auditTag, res.Added, res.Updated, res.Skipped))
	lines := []string{fmt.Sprintf("导入完成：新增 %d，更新 %d，跳过 %d。", len(res.Added), len(res.Updated), len(res.Skipped))}
	if len(res.Added) > 0 {
		lines = append(lines, "新增: "+strings.Join(res.Added, ", "))
	}
	if len(res.Updated) > 0 {
		lines = append(lines, "更新: "+strings.Join(res.Updated, ", "))
	}
	if len(res.Skipped) > 0 {
		lines = append(lines, "跳过（已存在，可 overwrite=true 覆盖）: "+strings.Join(res.Skipped, ", "))
	}
	return toolOutcome{Text: strings.Join(lines, "\n")}
}

func (s *Service) toolExtMCPRemove(sess *model.OpsAgentSession, args map[string]any) toolOutcome {
	return s.extMCPRemove(sessionAuditTag(sess.ID), args)
}

func (s *Service) extMCPRemove(auditTag string, args map[string]any) toolOutcome {
	if s.ext == nil {
		return toolOutcome{Failed: true, Text: "错误: 外部 MCP 未初始化"}
	}
	id, _ := args["id"].(string)
	id = strings.TrimSpace(id)
	if id == "" {
		return toolOutcome{Failed: true, Text: "错误: 缺少 id"}
	}
	if err := s.ext.Remove(id); err != nil {
		s.audit("extmcp.remove", fmt.Sprintf("%s id=%s error=%s", auditTag, id, trunc(err.Error(), 200)))
		return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
	}
	s.audit("extmcp.remove", fmt.Sprintf("%s id=%s", auditTag, id))
	return toolOutcome{Text: "已删除外部 MCP Server: " + id}
}

func (s *Service) toolExtMCPSync(ctx context.Context, sess *model.OpsAgentSession, args map[string]any) toolOutcome {
	return s.extMCPSync(ctx, sessionAuditTag(sess.ID), args)
}

func (s *Service) extMCPSync(ctx context.Context, auditTag string, args map[string]any) toolOutcome {
	if s.ext == nil {
		return toolOutcome{Failed: true, Text: "错误: 外部 MCP 未初始化"}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	id, _ := args["id"].(string)
	id = strings.TrimSpace(id)
	if id != "" {
		st, err := s.ext.Sync(ctx, id)
		if err != nil {
			return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
		}
		s.audit("extmcp.sync", fmt.Sprintf("%s id=%s tools=%d", auditTag, id, st.ToolCount))
		return toolOutcome{Text: fmt.Sprintf("同步完成：%s，工具 %d 个，只读 %d 个", id, st.ToolCount, st.ReadOnlyCount)}
	}
	var lines []string
	for _, sv := range s.ext.View() {
		if !sv.Enabled {
			continue
		}
		st, err := s.ext.Sync(ctx, sv.ID)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s: 同步失败: %v", sv.ID, err))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %d 个工具（只读 %d）", sv.ID, st.ToolCount, st.ReadOnlyCount))
	}
	if len(lines) == 0 {
		return toolOutcome{Text: "没有已启用的外部 MCP Server"}
	}
	s.audit("extmcp.sync", fmt.Sprintf("%s all", auditTag))
	return toolOutcome{Text: "同步结果:\n" + strings.Join(lines, "\n")}
}
