package opsagent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/terminal"
)

// agentTool 统一的工具表示：MCP 注册表工具 + 内建工具（记忆 / SSH 执行）+ 外部 MCP 工具。
type agentTool struct {
	Name     string
	Desc     string
	Schema   map[string]any
	Mutating bool
	Actions  map[string]mcp.ActionSpec
	Category string
	Legacy   bool
	Builtin  bool   // memory_* / host_exec
	Source   string // builtin | panel | ext（空按 panel 处理，兼容旧调用）
	Server   string // 外部工具所属 Server（Source=ext）
}

// observeBlocked observe 模式下对处置工具的拦截文案。
const observeBlocked = "（「仅观察」模式已阻止该处置操作。请分析现状并给出建议方案，不要尝试绕过。）"

// backgroundBlocked 后台会话（巡检/事件）默认禁止外部处置类工具的拦截文案。
const backgroundBlocked = "（后台任务（巡检/事件）默认禁止外部 MCP 的处置类工具。如需允许，请在设置「外部 MCP」中为该 Server 勾选「允许后台自动执行」。）"

// buildToolset 组装当前会话可用的工具表：
// MCP 注册表全量工具按防御模式过滤 + 内建工具（host_exec 需设置显式开启）+ 外部 MCP 工具。
// background=true（巡检/事件会话）时，外部处置类工具默认剔除（Server 显式开启才保留）。
func (s *Service) buildToolset(mode string, allowSSH, background bool) []agentTool {
	var out []agentTool
	for _, t := range s.reg.List() {
		if t.Legacy {
			continue // 旧工具仅保留 /mcp 兼容入口，不再注入 Agent，避免工具表膨胀
		}
		if mode == ModeObserve {
			if len(t.Actions) == 0 && t.Mutating {
				continue
			}
			if len(t.Actions) > 0 && !hasReadAction(t.Actions) {
				continue
			}
		}
		out = append(out, agentTool{
			Name: t.Name, Desc: t.Description, Schema: normalizeSchema(t.InputSchema),
			Mutating: t.Mutating, Actions: t.Actions, Category: t.Category, Source: "panel",
		})
	}
	if s.ext != nil {
		for _, t := range s.ext.Tools(mode, background) {
			out = append(out, agentTool{
				Name: t.Name, Desc: t.Desc, Schema: t.Schema,
				Mutating: t.Mutating, Source: "ext", Server: t.ServerID,
			})
		}
		out = append(out, s.extManageTools(mode, background)...)
	}
	out = append(out,
		agentTool{Name: "memory_save", Desc: "保存/更新一条长期记忆（跨会话生效）。适合记录主机特殊路径、故障结论、用户交代的事项",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"key":     map[string]any{"type": "string", "description": "记忆标识（简短，如 web-01.nginx.path）"},
				"content": map[string]any{"type": "string", "description": "记忆内容"},
				"scope":   map[string]any{"type": "string", "enum": []string{"global", "host"}, "description": "作用域：global 全局 / host 绑定某台主机，默认 global"},
				"hostId":  map[string]any{"type": "integer", "description": "scope=host 时的主机 ID"},
			}, "required": []string{"key", "content"}},
			Builtin: true},
		agentTool{Name: "memory_search", Desc: "检索长期记忆（关键词匹配 key 与内容，返回最相关/最新的若干条）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "关键词，缺省=返回最近记忆"},
				"limit": map[string]any{"type": "integer", "description": "条数，默认 10"},
			}},
			Builtin: true},
		agentTool{Name: "memory_forget", Desc: "删除一条长期记忆",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"key": map[string]any{"type": "string", "description": "要删除的记忆标识"},
			}, "required": []string{"key"}},
			Builtin: true},
		agentTool{Name: "kb_search", Desc: "检索运维知识库（人工维护的操作规范/手册/约定，如既定处置流程、变更规范）。返回条目 id、标题、标签与摘要",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "关键词，匹配标题/标签/内容"},
				"limit": map[string]any{"type": "integer", "description": "条数，默认 10"},
			}},
			Builtin: true},
		agentTool{Name: "kb_read", Desc: "按 id 读取知识库条目全文",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "integer", "description": "条目 id（来自 kb_search 或系统提示词中的常驻知识）"},
			}, "required": []string{"id"}},
			Builtin: true},
		todoTool(),
		subagentTool(),
		subagentWaitTool(),
		subagentListTool(),
	)
	// 提问需要真人回答：后台会话（巡检/事件）没有人盯着，不提供 ask_user。
	if !background {
		out = append(out, askTool())
	}
	if allowSSH && mode != ModeObserve {
		out = append(out, agentTool{Name: "host_exec", Desc: "在指定主机上通过 SSH 执行一段 shell 命令（输出截断）。危险能力：仅在结构化工具无法满足时使用，遵守先查询后行动",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"hostId":     map[string]any{"type": "integer", "description": "主机 ID"},
				"command":    map[string]any{"type": "string", "description": "要执行的 shell 命令（非交互）"},
				"timeoutSec": map[string]any{"type": "integer", "description": "超时秒数，默认 60，上限 180"},
			}, "required": []string{"hostId", "command"}},
			Mutating: true, Builtin: true})
	}
	// 部分模型网关对单次请求 tools 数组有 128/96 硬上限：超限时留痕，提示用户在设置里精简
	if len(out) > 96 {
		slog.Warn("Agent 工具数超过 96，部分模型网关可能拒绝请求", "session_mode", mode, "background", background, "tools", len(out))
	}
	return out
}

// normalizeSchema MCP InputSchema 缺 type/properties 时补齐为合法 JSON Schema。
func normalizeSchema(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	return out
}

// hasReadAction 域工具是否至少有一个只读动作（observe 模式保留该工具用于查询）。
func hasReadAction(actions map[string]mcp.ActionSpec) bool {
	for _, a := range actions {
		if !a.Mutating && !a.Destructive && (a.Scope == "" || a.Scope == "read") {
			return true
		}
	}
	return false
}

func hasMutatingAction(actions map[string]mcp.ActionSpec) bool {
	for _, a := range actions {
		if a.Mutating || a.Destructive || a.Scope == "write" || a.Scope == "admin" {
			return true
		}
	}
	return false
}

// toLLMTools 转为 OpenAI function calling 定义。
func toLLMTools(tools []agentTool) []llm.Tool {
	out := make([]llm.Tool, 0, len(tools))
	for _, t := range tools {
		desc := t.Desc
		if t.Mutating || hasMutatingAction(t.Actions) {
			desc += "【含处置动作】"
		}
		out = append(out, llm.Tool{Name: t.Name, Description: desc, Schema: t.Schema})
	}
	return out
}

// toolOutcome 一次工具执行的文本结果 + 需要落库/回传模型的图片附件。
type toolOutcome struct {
	Text        string
	Attachments []model.OpsAgentAttachmentRef
}

// dispatch 执行一次工具调用，返回作为 tool 消息回传给模型的结果文本。
// observe 模式对处置工具在此二次拦截（过滤之外的双保险）。
func (s *Service) dispatch(ctx context.Context, sess *model.OpsAgentSession, call llm.ToolCall) string {
	return s.dispatchRich(ctx, sess, call).Text
}

// dispatchRich 与 dispatch 相同的权限门控，但保留 MCP image 内容块：
// 图片先压缩落盘为附件（前端可展示），再把附件引用随 tool 消息回传模型。
// ctx 透传到外部 MCP 调用，停止/立即发送可取消网络请求。
func (s *Service) dispatchRich(ctx context.Context, sess *model.OpsAgentSession, call llm.ToolCall) toolOutcome {
	args := map[string]any{}
	if call.Arguments != "" {
		_ = json.Unmarshal([]byte(call.Arguments), &args)
	}
	switch call.Name {
	case "memory_save":
		return toolOutcome{Text: s.toolMemorySave(sess, args)}
	case "memory_search":
		return toolOutcome{Text: s.toolMemorySearch(args)}
	case "memory_forget":
		return toolOutcome{Text: s.toolMemoryForget(args)}
	case "kb_search":
		return toolOutcome{Text: s.toolKBSearch(args)}
	case "kb_read":
		return toolOutcome{Text: s.toolKBRead(args)}
	case "todo_write":
		return toolOutcome{Text: s.toolTodoWrite(sess, args)}
	case "host_exec":
		// 与处置类 MCP 工具同样的双保险：observe 模式下即使被唤起也不执行
		if sess.DefenseMode == ModeObserve {
			return toolOutcome{Text: observeBlocked}
		}
		return toolOutcome{Text: s.toolHostExec(args)}
	case "extmcp_list":
		return s.toolExtMCPList(sess)
	case "ask_user", "subagent", "subagent_wait":
		// 需要会话级的等待/子运行循环，execCall 已在分发前截获；走到这里说明调用来源异常。
		return toolOutcome{Text: "错误: 该工具只能由会话执行器处理"}
	case "subagent_list":
		return toolOutcome{Text: s.toolSubAgentList(sess)}
	}
	if s.ext != nil && (call.Name == "extmcp_import" || call.Name == "extmcp_remove" || call.Name == "extmcp_sync") {
		if sess.DefenseMode == ModeObserve {
			return toolOutcome{Text: observeBlocked}
		}
		if isBackgroundSession(sess) {
			return toolOutcome{Text: backgroundBlocked}
		}
		switch call.Name {
		case "extmcp_import":
			return s.toolExtMCPImport(ctx, sess, args)
		case "extmcp_remove":
			return s.toolExtMCPRemove(sess, args)
		case "extmcp_sync":
			return s.toolExtMCPSync(ctx, sess, args)
		}
	}
	// 外部 MCP 工具：先查反向映射（不解析名字前缀，避免工具名含下划线时歧义）
	if s.ext != nil {
		if et, ok := s.ext.Lookup(call.Name); ok {
			if et.Mutating && sess.DefenseMode == ModeObserve {
				return toolOutcome{Text: observeBlocked}
			}
			if et.Mutating && isBackgroundSession(sess) && !et.AllowBackgroundAuto {
				return toolOutcome{Text: backgroundBlocked}
			}
			start := time.Now()
			res, err := s.ext.Call(ctx, call.Name, args)
			if err != nil {
				s.audit("extmcp.call", fmt.Sprintf("server=%s tool=%s session=%d ms=%d error=%s",
					et.ServerID, et.Remote, sess.ID, time.Since(start).Milliseconds(), trunc(err.Error(), 200)))
				return toolOutcome{Text: "错误: " + err.Error()}
			}
			s.audit("extmcp.call", fmt.Sprintf("server=%s tool=%s session=%d ms=%d isError=%t",
				et.ServerID, et.Remote, sess.ID, time.Since(start).Milliseconds(), res.IsError))
			out := s.outcomeFromResult(sess, call.Name, res)
			prefix := "[外部MCP · " + et.ServerID + "/" + et.Remote + "]\n"
			if out.Text == "" {
				out.Text = prefix + "（无文本输出）"
			} else {
				out.Text = trunc(prefix+out.Text, 8000)
			}
			return out
		}
	}
	tool := s.reg.Get(call.Name)
	if tool == nil {
		return toolOutcome{Text: "工具不存在: " + call.Name}
	}
	if tool.Legacy {
		return toolOutcome{Text: "该工具已废弃，请改用对应的域工具（如 site_admin/app_admin/host_admin）"}
	}
	action := ""
	if len(tool.Actions) > 0 {
		action, _ = args["action"].(string)
	}
	spec, ok := mcp.ResolveActionSpec(tool.Actions, tool.Mutating, action)
	if !ok {
		return toolOutcome{Text: "错误: 未知 action " + action + "；可用动作见工具描述"}
	}
	if (spec.Mutating || spec.Destructive) && sess.DefenseMode == ModeObserve {
		return toolOutcome{Text: observeBlocked}
	}
	// 自动处置模式默认不放行 destructive：删除/恢复/防火墙 apply 等失败代价高，
	// 必须在「执行前确认」模式由人工确认（或管理员显式开启 allowDestructive）。
	if spec.Destructive && sess.DefenseMode == ModeAuto && !s.AgentConfig().AllowDestructive {
		return toolOutcome{Text: "（「自动处置」模式默认禁止危险动作（删除/恢复/防火墙应用等）。请切换到「执行前确认」模式由人工确认，或在 AI 设置中显式开启「允许自动执行危险动作」。）"}
	}
	// 会话已绑定主机时，文件工具默认操作这台机器（显式传 hostId:0 可强制读面板本机）。
	if (call.Name == "read_file" || call.Name == "write_file" || call.Name == "edit_file") && sess.HostID != nil {
		if _, ok := args["hostId"]; !ok {
			args["hostId"] = float64(*sess.HostID)
		}
	}
	started := time.Now()
	res, err := s.callTool(ctx, tool, args)
	detail := fmt.Sprintf("session=%d tool=%s action=%s ms=%d isError=%t args=%s",
		sess.ID, call.Name, action, time.Since(started).Milliseconds(), err != nil || (res != nil && res.IsError), auditArgSummary(args))
	s.audit("opsagent.tool.call", detail)
	if err != nil {
		return toolOutcome{Text: "错误: " + err.Error()}
	}
	return s.outcomeFromResult(sess, call.Name, res)
}

// callTool 带超时与 panic 隔离地执行面板 MCP 工具。
// Handler 没有 context 参数，无法真正取消；超时/停止后会话继续收尾，后台 goroutine 自行结束。
func (s *Service) callTool(ctx context.Context, tool *mcp.Tool, args map[string]any) (*mcp.ToolResult, error) {
	type outcome struct {
		res *mcp.ToolResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- outcome{err: fmt.Errorf("工具执行异常: %v", r)}
			}
		}()
		res, err := tool.Call(args)
		ch <- outcome{res: res, err: err}
	}()
	var timeoutC <-chan time.Time
	if toolCallTimeout > 0 {
		timer := time.NewTimer(toolCallTimeout)
		defer timer.Stop()
		timeoutC = timer.C
	}
	select {
	case out := <-ch:
		return out.res, out.err
	case <-ctx.Done():
		return nil, fmt.Errorf("工具执行已停止: %w", ctx.Err())
	case <-timeoutC:
		return nil, fmt.Errorf("工具执行超时（%s），已放弃本次调用", toolCallTimeout)
	}
}

// outcomeFromResult 把 MCP ToolResult 归一为 tool 消息文本 + 图片附件。
func (s *Service) outcomeFromResult(sess *model.OpsAgentSession, callName string, res *mcp.ToolResult) toolOutcome {
	var texts []string
	var refs []model.OpsAgentAttachmentRef
	for _, c := range res.Content {
		if c.Type != "image" || c.Data == "" {
			if strings.TrimSpace(c.Text) != "" {
				texts = append(texts, c.Text)
			}
			continue
		}
		data, derr := base64.StdEncoding.DecodeString(c.Data)
		if derr != nil {
			texts = append(texts, "（工具返回图片解码失败）")
			continue
		}
		att, aerr := s.SaveImageAttachment(sess.ID, "tool", callName+" 图片", c.MimeType, data)
		if aerr != nil {
			texts = append(texts, "（图片保存失败："+aerr.Error()+"）")
			continue
		}
		refs = append(refs, AttachmentRef(att))
		texts = append(texts, fmt.Sprintf("（图片已作为附件 #%d 回传：%s %dx%d）", att.ID, att.MimeType, att.Width, att.Height))
	}
	text := trunc(strings.TrimSpace(strings.Join(texts, "\n")), 8000)
	if text == "" && len(refs) > 0 {
		text = "（已读取图片，见附件）"
	}
	if res.IsError && !strings.HasPrefix(text, "错误:") {
		text = "错误: " + text
	}
	return toolOutcome{Text: text, Attachments: refs}
}

// isBackgroundSession 巡检/事件等自动会话：外部处置工具默认不注入、调用时二次拦截。
func isBackgroundSession(sess *model.OpsAgentSession) bool {
	if sess == nil {
		return false
	}
	src := strings.TrimSpace(sess.Source)
	return src == "inspect" || strings.HasPrefix(src, "event:")
}

// needsConfirm 该调用是否需要走「执行前确认」。
func needsConfirm(mode string, t agentTool, action string) bool {
	if mode != ModeConfirm {
		return false
	}
	spec, ok := mcp.ResolveActionSpec(t.Actions, t.Mutating, action)
	if !ok {
		return true // 未知动作先挂起，避免直接执行
	}
	return spec.Mutating || spec.Destructive
}

func lookupTool(s *Service, name string) *agentTool {
	for _, t := range s.buildToolsetUnfiltered() {
		if t.Name == name {
			return &t
		}
	}
	return nil
}

// callAction 从工具调用 JSON 参数中取 action（域工具门控用）。
func callAction(arguments string) string {
	if strings.TrimSpace(arguments) == "" {
		return ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return ""
	}
	v, _ := args["action"].(string)
	return strings.TrimSpace(v)
}

// buildToolsetUnfiltered 全量工具（含 observe 会过滤掉的处置工具），供确认门控查表。
func (s *Service) buildToolsetUnfiltered() []agentTool {
	var out []agentTool
	for _, t := range s.reg.List() {
		out = append(out, agentTool{
			Name: t.Name, Desc: t.Description, Schema: t.InputSchema,
			Mutating: t.Mutating, Actions: t.Actions, Category: t.Category, Legacy: t.Legacy, Source: "panel",
		})
	}
	if s.ext != nil {
		// 外部工具全量（含 dispose 类），否则 confirm 模式查表会报「工具不存在」
		for _, t := range s.ext.AllTools() {
			out = append(out, agentTool{Name: t.Name, Desc: t.Desc, Schema: t.Schema, Mutating: t.Mutating, Source: "ext", Server: t.ServerID})
		}
		out = append(out, s.extManageAllTools()...)
	}
	cfg := s.AgentConfig()
	out = append(out,
		agentTool{Name: "memory_save", Builtin: true},
		agentTool{Name: "memory_search", Builtin: true},
		agentTool{Name: "memory_forget", Builtin: true},
		agentTool{Name: "kb_search", Builtin: true},
		agentTool{Name: "kb_read", Builtin: true},
		todoTool(),
		askTool(),
		subagentTool(),
		subagentWaitTool(),
		subagentListTool(),
	)
	if cfg.AllowSSHExec {
		out = append(out, agentTool{Name: "host_exec", Mutating: true, Builtin: true})
	}
	return out
}

// ToolInfo UI 工具清单展示项（按当前会话防御模式过滤后的真实可用工具）。
type ToolInfo struct {
	Name     string                    `json:"name"`
	Desc     string                    `json:"desc"`
	Mutating bool                      `json:"mutating"`
	Builtin  bool                      `json:"builtin"`
	Source   string                    `json:"source"` // builtin | panel | ext
	Server   string                    `json:"server,omitempty"`
	Category string                    `json:"category,omitempty"`
	Actions  map[string]mcp.ActionSpec `json:"actions,omitempty"`
	Legacy   bool                      `json:"legacy,omitempty"`
}

// ToolList 返回某会话（或某防御模式草稿）当前可用的工具清单。
// sessionID>0 时以会话的模式/来源为准；否则使用传入的 mode（非法值按仅观察处理）。
func (s *Service) ToolList(sessionID uint, mode string) ([]ToolInfo, error) {
	background := false
	if sessionID > 0 {
		sess, err := s.GetSession(sessionID)
		if err != nil {
			return nil, err
		}
		mode = sess.DefenseMode
		background = isBackgroundSession(sess)
	}
	switch mode {
	case ModeObserve, ModeConfirm, ModeAuto:
	default:
		mode = ModeObserve
	}
	tools := s.buildToolset(mode, s.AgentConfig().AllowSSHExec, background)
	out := make([]ToolInfo, 0, len(tools))
	for _, t := range tools {
		src := t.Source
		if src == "" {
			src = "panel"
		}
		out = append(out, ToolInfo{
			Name: t.Name, Desc: t.Desc, Mutating: t.Mutating, Builtin: t.Builtin,
			Source: src, Server: t.Server, Category: t.Category, Actions: t.Actions, Legacy: t.Legacy,
		})
	}
	return out, nil
}

// ---- 内建工具实现 ----

func (s *Service) toolMemorySave(sess *model.OpsAgentSession, args map[string]any) string {
	s.memoryMu.Lock()
	defer s.memoryMu.Unlock()
	key, _ := args["key"].(string)
	content, _ := args["content"].(string)
	if strings.TrimSpace(key) == "" || strings.TrimSpace(content) == "" {
		return "错误: key 与 content 必填"
	}
	scope, _ := args["scope"].(string)
	if scope != "host" {
		scope = "global"
	}
	ref := ""
	if scope == "host" {
		if sess.HostID != nil {
			ref = strconv.FormatUint(uint64(*sess.HostID), 10)
		} else if id := numOf(args["hostId"]); id > 0 {
			ref = strconv.FormatUint(uint64(id), 10)
		} else {
			return "错误: scope=host 需要提供 hostId（或会话绑定主机）"
		}
	}
	var rec model.OpsAgentMemory
	err := s.db.Where("scope = ? AND ref_id = ? AND key = ?", scope, ref, key).First(&rec).Error
	if err != nil {
		rec = model.OpsAgentMemory{Scope: scope, RefID: ref, Key: key, Content: content}
		err = s.db.Create(&rec).Error
	} else {
		rec.Content = content
		err = s.db.Save(&rec).Error
	}
	if err != nil {
		return "错误: " + err.Error()
	}
	return "已保存记忆: [" + key + "] " + trunc(content, 200)
}

func (s *Service) toolMemorySearch(args map[string]any) string {
	q, _ := args["query"].(string)
	limit := int(numOf(args["limit"]))
	if limit <= 0 || limit > 30 {
		limit = 10
	}
	q = strings.TrimSpace(q)
	tx := s.db.Model(&model.OpsAgentMemory{})
	if q != "" {
		like := "%" + q + "%"
		tx = tx.Where("key LIKE ? OR content LIKE ?", like, like)
	}
	var list []model.OpsAgentMemory
	if err := tx.Order("updated_at desc").Limit(limit).Find(&list).Error; err != nil {
		return "错误: " + err.Error()
	}
	if len(list) == 0 {
		return "（无匹配记忆）"
	}
	out := make([]string, 0, len(list))
	for _, m := range list {
		out = append(out, fmt.Sprintf("#%d [%s] %s", m.ID, m.Key, m.Content))
	}
	return strings.Join(out, "\n")
}

func (s *Service) toolMemoryForget(args map[string]any) string {
	s.memoryMu.Lock()
	defer s.memoryMu.Unlock()
	key, _ := args["key"].(string)
	if strings.TrimSpace(key) == "" {
		return "错误: key 必填"
	}
	res := s.db.Where("key = ?", key).Delete(&model.OpsAgentMemory{})
	if res.Error != nil {
		return "错误: " + res.Error.Error()
	}
	if res.RowsAffected == 0 {
		return "未找到该记忆: " + key
	}
	return fmt.Sprintf("已删除 %d 条记忆", res.RowsAffected)
}

// toolHostExec 通过面板 SSH 通道在主机上执行命令（config.AllowSSHExec 显式开启才注册）。
func (s *Service) toolHostExec(args map[string]any) string {
	hostID := uint(numOf(args["hostId"]))
	command, _ := args["command"].(string)
	if hostID == 0 || strings.TrimSpace(command) == "" {
		return "错误: hostId 与 command 必填"
	}
	timeout := int(numOf(args["timeoutSec"]))
	if timeout <= 0 {
		timeout = 60
	}
	if timeout > 180 {
		timeout = 180
	}
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return "错误: 主机不存在"
	}
	if h.Local {
		return "错误: 内置本机不支持 SSH 执行（本机操作请使用结构化工具）"
	}
	if h.AuthType == "none" {
		return fmt.Sprintf("错误: 主机 #%d「%s」是 Agent 托管主机，未配置 SSH 凭据，host_exec 不可用；"+
			"请改用结构化工具，或在主机设置中补充 SSH 凭据", hostID, h.Name)
	}
	client, err := terminal.DialHostByID(s.db, s.box, hostID)
	if err != nil {
		return "错误: SSH 连接失败: " + err.Error()
	}
	defer client.Close()
	done := make(chan struct{})
	var out string
	var runErr error
	go func() {
		defer close(done)
		out, runErr = agent.RunScript(client, command)
	}()
	select {
	case <-done:
	case <-time.After(time.Duration(timeout) * time.Second):
		return "错误: 执行超时（" + strconv.Itoa(timeout) + " 秒），命令可能仍在目标机运行，请检查"
	}
	if runErr != nil {
		// 退出码非零也是有效结果：必须把 stdout/stderr 一起回给模型。
		// 否则像 `cd ... && grep ... && mysql ...` 这类 && 链在 grep 不匹配时
		// 会静默退出 1，模型只看到「Process exited with status 1」，无法定位。
		msg := strings.TrimSpace(out)
		hint := ""
		if msg == "" {
			msg = "（命令没有产生 stdout/stderr）"
			hint = "\n提示: 非零退出且没有任何输出，常见原因是 && 链中的前置命令（cd/grep/test 等）静默失败；" +
				"请拆开逐段执行，或用 set -x 重跑一次定位。"
		}
		return "错误: " + runErr.Error() + "\n输出:\n" + trunc(msg, 8000) + hint
	}
	s.audit("opsagent.host_exec", fmt.Sprintf("host=%d cmd=%s", hostID, trunc(command, 200)))
	return trunc(strings.TrimSpace(out), 8000)
}

// sensitiveArgKey 判断参数字段是否属于凭据类，落库/回传前必须脱敏。
func sensitiveArgKey(lk string) bool {
	return strings.Contains(lk, "password") || strings.Contains(lk, "passphrase") ||
		strings.Contains(lk, "privatekey") || strings.Contains(lk, "private_key") ||
		strings.Contains(lk, "token") || strings.Contains(lk, "secret") ||
		strings.Contains(lk, "apikey") || strings.Contains(lk, "api_key") ||
		strings.Contains(lk, "authorization") || strings.Contains(lk, "keypem") || strings.Contains(lk, "key_pem")
}

// sanitizeToolArgs 持久化/回传前脱敏工具参数：凭据字段替换为 ***，超长普通字符串截断；
// 不做 audit 的 content/config 概括，避免模型下一轮看不到自己实际写入的参数结构。
func sanitizeToolArgs(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args) != nil {
		return raw
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		if sensitiveArgKey(strings.ToLower(k)) {
			out[k] = "***"
			continue
		}
		if str, ok := v.(string); ok {
			out[k] = trunc(str, 4000)
			continue
		}
		out[k] = v
	}
	b, _ := json.Marshal(out)
	return trunc(string(b), 12000)
}

// auditArgSummary 工具参数审计摘要：敏感字段脱敏，字符串截断，避免日志泄密/膨胀。
func auditArgSummary(args map[string]any) string {
	out := map[string]any{}
	for k, v := range args {
		lk := strings.ToLower(k)
		switch {
		case sensitiveArgKey(lk):
			out[k] = "***"
		case lk == "content" || lk == "body" || lk == "conf":
			if str, ok := v.(string); ok {
				out[k] = fmt.Sprintf("<%d bytes>", len(str))
			} else {
				out[k] = "…"
			}
		case strings.Contains(lk, "config"):
			out[k] = "…"
		default:
			if str, ok := v.(string); ok {
				out[k] = trunc(str, 120)
			} else {
				out[k] = v
			}
		}
	}
	b, _ := json.Marshal(out)
	return trunc(string(b), 800)
}

// audit 智能体动作留痕（无 HTTP 上下文，IP 记为 opsagent）。
func (s *Service) audit(action, detail string) {
	s.db.Create(&model.AuditLog{Time: time.Now(), Action: action, Detail: detail, IP: "opsagent"})
}

func trunc(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "\n…（截断）"
}

// numOf 兼容 LLM 可能给出的 float64 / json.Number 参数值。
func numOf(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case uint:
		return int64(x)
	case uint64:
		return int64(x)
	case uint32:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}
