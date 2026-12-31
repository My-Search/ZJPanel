package opsagent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

// agentTool 统一的工具表示：MCP 注册表工具 + 内建工具（记忆 / SSH 执行）+ 外部 MCP 工具。
type agentTool struct {
	Name     string
	Desc     string
	Schema   map[string]any
	Mutating bool
	Actions  map[string]mcp.ActionSpec
	Category string
	Group    string // 收纳组 key（plugin:<id>）；空 = 核心工具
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
// MCP 注册表全量工具按防御模式过滤 + 内建工具（确认模式下 host_exec 需设置显式开启）+ 外部 MCP 工具。
// background=true（巡检/事件会话）时，外部处置类工具默认剔除（auto 已授权或 Server 显式开启才保留）。
func (s *Service) buildToolset(mode string, allowSSH, background bool) []agentTool {
	var out []agentTool
	for _, t := range s.reg.List() {
		if t.Legacy {
			continue // 旧工具仅保留 /mcp 兼容入口，不再注入 Agent，避免工具表膨胀
		}
		if t.AgentBuiltin {
			continue // 内建能力的对外 MCP 注册项；内置 Agent 用下面追加的会话级实现
		}
		if t.Group != "" {
			continue // 插件工具按 plugin:<id> 组收纳，经 expand_tools / call_tool 按需使用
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
		for _, t := range s.ext.Tools(mode, background && mode != ModeAuto) {
			out = append(out, agentTool{
				Name: t.Name, Desc: t.Desc, Schema: t.Schema,
				Mutating: t.Mutating, Source: "ext", Server: t.ServerID,
			})
		}
		out = append(out, s.extManageTools(mode, background)...)
	}
	out = append(out, memoryKBTools()...)
	out = append(out, operationsTool())
	out = append(out,
		todoTool(),
		subagentTool(),
		awaitTool(),
		cancelTool(),
		subagentListTool(),
	)
	// 提问需要真人回答：后台会话（巡检/事件）没有人盯着，不提供 ask_user。
	if !background {
		out = append(out, askTool())
	}
	if mode == ModeAuto || (mode == ModeConfirm && allowSSH) {
		out = append(out, hostExecTool())
	}
	// 部分模型网关对单次请求 tools 数组有 128/96 硬上限：超限时留痕，提示用户在设置里精简
	if len(out) > 96 {
		slog.Warn("Agent 工具数超过 96，部分模型网关可能拒绝请求", "session_mode", mode, "background", background, "tools", len(out))
	}
	return out
}

// memoryKBTools 长期记忆 / 知识库内建工具定义。内置 Agent 与外部 MCP 注册表
// （RegisterMCPTools）共用同一份 schema，避免两处描述漂移。
func memoryKBTools() []agentTool {
	return []agentTool{
		{Name: "memory_save", Desc: "保存/更新一条长期记忆（跨会话生效）。适合记录主机特殊路径、故障结论、用户交代的事项",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"key":     map[string]any{"type": "string", "description": "记忆标识（简短，如 web-01.nginx.path）"},
				"content": map[string]any{"type": "string", "description": "记忆内容"},
				"kind":    map[string]any{"type": "string", "enum": []string{"fact", "preference", "dependency", "procedure", "success", "failure"}},
				"ttlDays": map[string]any{"type": "integer", "minimum": 0, "maximum": 365, "description": "有效期天数。偏好默认长期，其他新记忆默认 90 天"},
				"scope":   map[string]any{"type": "string", "enum": []string{"global", "host"}, "description": "作用域：global 全局 / host 绑定某台主机，默认 global"},
				"hostId":  map[string]any{"type": "integer", "description": "scope=host 时的主机 ID"},
			}, "required": []string{"key", "content"}},
			Builtin: true},
		{Name: "memory_search", Desc: "检索长期记忆（关键词匹配 key 与内容，返回最相关/最新的若干条）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "关键词，缺省=返回最近记忆"},
				"limit": map[string]any{"type": "integer", "description": "条数，默认 10"},
			}},
			Builtin: true},
		{Name: "memory_forget", Desc: "删除一条长期记忆",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"key": map[string]any{"type": "string", "description": "要删除的记忆标识"},
			}, "required": []string{"key"}},
			Builtin: true},
		{Name: "kb_search", Desc: "检索运维知识库（人工维护的操作规范/手册/约定，如既定处置流程、变更规范）。返回条目 id、标题、标签与摘要",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "关键词，匹配标题/标签/内容"},
				"limit": map[string]any{"type": "integer", "description": "条数，默认 10"},
			}},
			Builtin: true},
		{Name: "kb_read", Desc: "按 id 读取知识库条目全文",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "integer", "description": "条目 id（来自 kb_search 或系统提示词中的常驻知识）"},
			}, "required": []string{"id"}},
			Builtin: true},
	}
}

// hostExecTool host_exec 内建工具定义（内置 Agent 与外部 MCP 入口共用）。
func hostExecTool() agentTool {
	return agentTool{Name: "host_exec",
		Desc: "在指定主机上执行一段 shell 命令（输出截断）。执行通道按主机自动选：Agent 托管主机由主机 Agent 本机执行（不需要 SSH），内置本机在面板进程内执行，其余主机走 SSH。默认前台阻塞等待 60 秒，超时后命令不终止、自动转后台并返回 cmd:<id>；" +
			"随后用 await 等待结果或用 cancel 终止，不能把任务悬空。危险能力：仅在结构化工具无法满足时使用，遵守先查询后行动",
		Schema:   hostExecSchema("主机 ID；省略时使用会话绑定主机"),
		Mutating: true, Builtin: true}
}

// hostExecSchema host_exec 的入参 schema；hostIDDesc 区分会话（省略=会话绑定主机）
// 与外部 MCP（省略=内置「本机」）两种默认语义。
func hostExecSchema(hostIDDesc string) map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"hostId":  map[string]any{"type": "integer", "description": hostIDDesc},
		"command": map[string]any{"type": "string", "description": "要执行的 shell 命令（非交互）"},
		"shell": map[string]any{"type": "string", "enum": []string{"sh", "bash", "cmd", "powershell"},
			"description": "可选外壳，省略=目标平台默认（Unix sh -lc、Windows cmd /c）；Windows 可用 powershell，Unix 可用 bash"},
		"timeoutSec": map[string]any{"type": "integer", "minimum": 1, "maximum": hostExecMaxWaitSec,
			"description": "前台阻塞等待秒数，默认 60；超时自动转后台继续运行，不会终止命令"},
	}, "required": []string{"command"}}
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
	Failed      bool
	Unknown     bool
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
	case "ops_context":
		return s.operationsContext(ctx, sess, args)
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
		// 与处置类 MCP 工具同样的双保险：observe 模式下即使被唤起也不执行。
		if sess.DefenseMode == ModeObserve {
			return toolOutcome{Text: observeBlocked}
		}
		return toolOutcome{Failed: true, Text: "错误: 该工具只能由会话执行器处理"}
	case "await", "subagent_wait":
		// await 需要会话级等待与工具行回写，execCall 已在分发前截获；
		// 走到这里说明调用来源异常。
		return toolOutcome{Failed: true, Text: "错误: 该工具只能由会话执行器处理"}
	case "cancel":
		return toolOutcome{Text: s.toolCancel(sess, args)}
	case "extmcp_list":
		return s.toolExtMCPList(sess)
	case "ask_user", "subagent":
		// 需要会话级的等待/子运行循环，execCall 已在分发前截获；走到这里说明调用来源异常。
		return toolOutcome{Failed: true, Text: "错误: 该工具只能由会话执行器处理"}
	case "subagent_list":
		return toolOutcome{Text: s.toolSubAgentList(sess)}
	}
	if s.ext != nil && (call.Name == "extmcp_import" || call.Name == "extmcp_remove" || call.Name == "extmcp_sync") {
		if sess.DefenseMode == ModeObserve {
			return toolOutcome{Text: observeBlocked}
		}
		if isBackgroundSession(sess) {
			return toolOutcome{Failed: true, Text: backgroundBlocked}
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
			if et.Mutating && sess.DefenseMode != ModeAuto && isBackgroundSession(sess) && !et.AllowBackgroundAuto {
				return toolOutcome{Failed: true, Text: backgroundBlocked}
			}
			start := time.Now()
			res, err := s.ext.Call(ctx, call.Name, args)
			if err != nil {
				s.audit("extmcp.call", fmt.Sprintf("server=%s tool=%s session=%d ms=%d error=%s",
					et.ServerID, et.Remote, sess.ID, time.Since(start).Milliseconds(), trunc(err.Error(), 200)))
				return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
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
	// call_tool：统一调度收纳组插件工具；目标工具的风险门控、审计与结果归一
	// 全部作用在内层，不能只审外层入口。
	if call.Name == mcp.CallToolName {
		return s.dispatchNestedPanelTool(ctx, sess, args)
	}
	tool, toolArgs := s.reg.Resolve(call.Name, args)
	if tool == nil {
		return toolOutcome{Text: "工具不存在: " + call.Name}
	}
	if tool.AgentBuiltin {
		// 内建能力的对外 MCP 注册项：内置 Agent 的会话级实现应已在上方拦截/分派；
		// 走到这里说明当前环境缺少对应能力（如外部 MCP 未初始化）。
		return toolOutcome{Failed: true, Text: "错误: 工具 " + call.Name + " 当前不可用"}
	}
	if tool.Legacy {
		return toolOutcome{Text: "该工具已废弃，请改用对应的域工具（如 site_admin/app_admin/host_admin）"}
	}
	// 内置 Agent 不直接调用收纳组工具：工具表里已无这些名字，直调只可能是模型幻觉。
	if tool.Group != "" {
		return toolOutcome{Text: "该工具属于收纳组 " + tool.Group + "，请先调用 " +
			mcp.ExpandToolsName + " 展开，再用 " + mcp.CallToolName + " 调用"}
	}
	return s.executePanelTool(ctx, sess, tool, toolArgs, "")
}

// dispatchNestedPanelTool 执行 call_tool：解析目标工具后复用面板工具的风险门控。
func (s *Service) dispatchNestedPanelTool(ctx context.Context, sess *model.OpsAgentSession, args map[string]any) toolOutcome {
	target, innerArgs, err := mcp.ResolveNested(s.reg, args)
	if err != nil {
		return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
	}
	if target.AgentBuiltin {
		// 这些工具在外部 /mcp 走无会话实现；内置 Agent 必须用会话级执行路径
		// （否则 host_exec/subagent 等会绕过会话防御模式与审批）。
		return toolOutcome{Failed: true, Text: "错误: 工具 " + target.Name + " 不能经 call_tool 中转（内置 Agent 请直接调用）"}
	}
	return s.executePanelTool(ctx, sess, target, innerArgs, mcp.CallToolName)
}

// executePanelTool 执行一次面板/插件工具调用，含动作风险、防御模式与审计。
// via 为嵌套调用来源（call_tool），普通直调为空。
func (s *Service) executePanelTool(ctx context.Context, sess *model.OpsAgentSession, tool *mcp.Tool, args map[string]any, via string) toolOutcome {
	action := ""
	if len(tool.Actions) > 0 {
		action, _ = args["action"].(string)
	}
	spec, ok := mcp.ResolveActionSpec(tool.Actions, tool.Mutating, action)
	if !ok {
		return toolOutcome{Failed: true, Text: "错误: 未知 action " + action + "；可用动作见工具描述"}
	}
	if (spec.Mutating || spec.Destructive) && sess.DefenseMode == ModeObserve {
		return toolOutcome{Text: observeBlocked}
	}
	// 会话已绑定主机时，文件工具默认操作这台机器（显式传 hostId:0 可强制读面板本机）。
	if (tool.Name == "read_file" || tool.Name == "write_file" || tool.Name == "edit_file") && sess.HostID != nil {
		if _, ok := args["hostId"]; !ok {
			args["hostId"] = float64(*sess.HostID)
		}
	}
	started := time.Now()
	res, err := s.callTool(ctx, tool, args)
	detail := fmt.Sprintf("%s tool=%s", sessionAuditTag(sess.ID), tool.Name)
	if action != "" {
		detail += " action=" + action
	}
	if via != "" {
		detail += " via=" + via
	}
	detail += fmt.Sprintf(" ms=%d isError=%t args=%s",
		time.Since(started).Milliseconds(), err != nil || (res != nil && res.IsError), auditArgSummary(args))
	s.audit("opsagent.tool.call", detail)
	// 只有「调用方停止等待」才无法判断目标状态；处理器自己返回的取消错误仍是明确失败。
	if errors.Is(err, errToolWaitEnded) {
		return unknownToolOutcome(err)
	}
	if err != nil {
		return toolOutcome{Failed: true, Text: "错误: " + err.Error()}
	}
	// expand_tools 的返回值是整组工具的完整 schema，按普通工具 8000 字截断会让模型
	// 拿到残缺定义；read_file 按自己的字符预算收缩内容，同样需要放宽。
	maxText := 8000
	switch tool.Name {
	case mcp.ExpandToolsName:
		maxText = 64000
	case "read_file":
		maxText = readTextBudgetChars
	}
	return s.outcomeFromResultLimit(sess, tool.Name, res, maxText)
}

var errToolWaitEnded = errors.New("tool wait ended")

// callTool 隔离工具异常；调用方停止等待不等于目标已经停止执行。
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
		res, err := tool.CallCtx(ctx, args)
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
		return nil, fmt.Errorf("%w: %w", errToolWaitEnded, ctx.Err())
	case <-timeoutC:
		return nil, fmt.Errorf("%w: %w (%s)", errToolWaitEnded, context.DeadlineExceeded, toolCallTimeout)
	}
}

// outcomeFromResult 把 MCP ToolResult 归一为 tool 消息文本 + 图片附件。
func (s *Service) outcomeFromResult(sess *model.OpsAgentSession, callName string, res *mcp.ToolResult) toolOutcome {
	return s.outcomeFromResultLimit(sess, callName, res, 8000)
}

// outcomeFromResultLimit 同上，但可控文本上限：expand_tools 返回整组工具 schema，
// 不能按普通工具结果的 8000 字截断，否则模型拿到的是残缺定义。
func (s *Service) outcomeFromResultLimit(sess *model.OpsAgentSession, callName string, res *mcp.ToolResult, maxText int) toolOutcome {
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
	text := trunc(strings.TrimSpace(strings.Join(texts, "\n")), maxText)
	if text == "" && len(refs) > 0 {
		text = "（已读取图片，见附件）"
	}
	if res.IsError && !strings.HasPrefix(text, "错误:") {
		text = "错误: " + text
	}
	return toolOutcome{Text: text, Attachments: refs, Failed: res.IsError}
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

// agentToolOf 把注册表工具转换为确认门控使用的工具视图（不参与工具表过滤）。
func agentToolOf(t *mcp.Tool) agentTool {
	return agentTool{
		Name: t.Name, Desc: t.Description, Schema: normalizeSchema(t.InputSchema),
		Mutating: t.Mutating, Actions: t.Actions, Category: t.Category, Legacy: t.Legacy,
		Source: "panel", Group: t.Group,
	}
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
		if t.AgentBuiltin {
			continue // 内建能力的对外 MCP 注册项；下面已追加同名会话级定义
		}
		out = append(out, agentTool{
			Name: t.Name, Desc: t.Description, Schema: t.InputSchema,
			Mutating: t.Mutating, Actions: t.Actions, Category: t.Category, Legacy: t.Legacy, Source: "panel",
			Group: t.Group,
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
		operationsTool(),
		agentTool{Name: "memory_save", Builtin: true},
		agentTool{Name: "memory_search", Builtin: true},
		agentTool{Name: "memory_forget", Builtin: true},
		agentTool{Name: "kb_search", Builtin: true},
		agentTool{Name: "kb_read", Builtin: true},
		todoTool(),
		askTool(),
		subagentTool(),
		awaitTool(),
		cancelTool(),
		subagentListTool(),
		// 旧名保留在 unfiltered 里只用于历史调用/测试查表，不再注入模型工具表。
		subagentWaitTool(),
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
	return s.saveMemoryFrom(sess.HostID, args, fmt.Sprintf("session:%d", sess.ID))
}

// memorySave 保存/更新一条长期记忆。sessionHostID 为会话绑定主机：nil 表示无会话调用
// （外部 MCP 入口），scope=host 时只认 hostId 参数。
func (s *Service) memorySave(sessionHostID *uint, args map[string]any) string {
	return s.saveMemoryFrom(sessionHostID, args, "mcp")
}
func (s *Service) saveMemoryFrom(sessionHostID *uint, args map[string]any, source string) string {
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
		if sessionHostID != nil {
			ref = strconv.FormatUint(uint64(*sessionHostID), 10)
		} else if id := numOf(args["hostId"]); id > 0 {
			ref = strconv.FormatUint(uint64(id), 10)
		} else {
			return "错误: scope=host 需要提供 hostId"
		}
	}
	var rec model.OpsAgentMemory
	kind := strArg(args, "kind")
	switch kind {
	case "":
		kind = "fact"
	case "fact", "preference", "dependency", "procedure", "success", "failure":
	default:
		return i18n.L("opsagent.ops.invalid", nil)
	}
	days := numOf(args["ttlDays"])
	if raw, ok := args["ttlDays"]; ok && resourceID(raw) == 0 && fmt.Sprint(raw) != "0" {
		return i18n.L("opsagent.ops.invalid", nil)
	}
	if days < 0 || days > 365 {
		return i18n.L("opsagent.ops.invalid", nil)
	}
	if days == 0 && kind != "preference" {
		days = 90
	}
	if err := s.db.Where("scope = ? AND ref_id = ? AND key = ?", scope, ref, key).Limit(1).Find(&rec).Error; err != nil {
		return "错误: " + err.Error()
	}
	rec.Scope, rec.RefID, rec.Key, rec.Content = scope, ref, key, content
	rec.Kind, rec.Source, rec.ExpiresAt = kind, source, nil
	if days > 0 {
		end := time.Now().AddDate(0, 0, int(days))
		rec.ExpiresAt = &end
	}
	if err := s.db.Save(&rec).Error; err != nil {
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
	tx := s.db.Model(&model.OpsAgentMemory{}).Where("expires_at IS NULL OR expires_at > ?", time.Now())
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
		out = append(out, fmt.Sprintf("#%d [%s] %s (%s)", m.ID, m.Key, trunc(m.Content, 1000), memoryProvenance(m)))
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
	b, _ := json.Marshal(sanitizeArgMap(args, 4000, false))
	return trunc(string(b), 12000)
}

// sanitizeArgMap 递归脱敏参数：call_tool 的 arguments 是嵌套对象，凭据字段
// 可能藏在第二层，不能只扫顶层键。audit=true 时额外把正文类字段压成字节数。
func sanitizeArgMap(args map[string]any, maxStr int, audit bool) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		lk := strings.ToLower(k)
		if sensitiveArgKey(lk) {
			out[k] = "***"
			continue
		}
		if audit {
			switch {
			case lk == "content" || lk == "body" || lk == "conf":
				if str, ok := v.(string); ok {
					out[k] = fmt.Sprintf("<%d bytes>", len(str))
				} else {
					out[k] = "…"
				}
				continue
			case strings.Contains(lk, "config"):
				out[k] = "…"
				continue
			}
		}
		out[k] = sanitizeArgValue(v, maxStr, audit)
	}
	return out
}

func sanitizeArgValue(v any, maxStr int, audit bool) any {
	switch x := v.(type) {
	case map[string]any:
		return sanitizeArgMap(x, maxStr, audit)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = sanitizeArgValue(x[i], maxStr, audit)
		}
		return out
	case string:
		return trunc(x, maxStr)
	default:
		return v
	}
}

// auditArgSummary 工具参数审计摘要：敏感字段脱敏，字符串截断，避免日志泄密/膨胀。
func auditArgSummary(args map[string]any) string {
	b, _ := json.Marshal(sanitizeArgMap(args, 120, true))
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
