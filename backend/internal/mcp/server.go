package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/pkg"
)

// Registry 聚合工具注册表：核心工具 + 插件声明的工具（统一暴露给外部 MCP 客户端）。
// 插件工具名强制加前缀 <pluginId>_<name> 防冲突；插件禁用即整体移除。

type ActionSpec struct {
	Mutating    bool   `json:"mutating"`
	Destructive bool   `json:"destructive"`
	LongRunning bool   `json:"longRunning"`
	Scope       string `json:"scope"` // read | write | admin；空按 Mutating 推导
	Desc        string `json:"desc"`
}

type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	// Handler 文本结果（绝大多数面板/插件工具）。
	Handler func(args map[string]any) (string, error)
	// RichHandler 需要返回图片等结构化内容时使用（文件/图片工具）；与 Handler 二选一。
	RichHandler func(args map[string]any) (*ToolResult, error)
	// CtxHandler / CtxRichHandler 与上面两只同义，但接收调用方 context：
	// 网络型工具（如插件继承的远程 MCP）用它才能真正响应「停止」。
	CtxHandler     func(ctx context.Context, args map[string]any) (string, error)
	CtxRichHandler func(ctx context.Context, args map[string]any) (*ToolResult, error)
	Owner          string // core | pluginId
	// Mutating 标记处置类（改变系统状态）的工具：AI 运维智能体在「仅观察」模式下
	// 从工具表剔除、在「执行前确认」模式下拦截挂起（确认后才执行）。普通 MCP 调用不受影响。
	Mutating bool
	// Category 工具分类（site/app/cert/host/firewall/backup/...），用于 UI 分组与提示词。
	Category string
	// Actions 域级工具的分动作风险；为空时按 Mutating 单动作处理。
	Actions map[string]ActionSpec
	// Legacy 旧工具兼容入口：/mcp 仍暴露，内置 Agent 不再注入。
	Legacy bool
	// AgentBuiltin 内置运维 Agent 能力（记忆/知识库/子代理/host_exec/外部 MCP 管理）的
	// 无会话对外入口：外部 /mcp 客户端直接可见可用；内置 Agent 自身仍用会话级实现，
	// 组装工具表时跳过这些注册项，避免与内建工具重名。
	AgentBuiltin bool
	// Group 收纳组 key（如 plugin:cloudflare）。空表示核心工具，始终出现在 tools/list；
	// 组内工具默认收纳（不在 tools/list 中出现），仍需经统一元工具按需展开后调用。
	Group        string
	GroupLabel   string // 组展示名（插件名）
	GroupSummary string // 组说明（插件描述）
	// Nested 嵌套调用元数据：参数中携带目标工具名与参数，Server 与内置 Agent
	// 在各自入口识别后把权限/确认/审计作用于目标工具（call_tool 使用）。
	Nested *NestedSpec
}

// NestedSpec 声明一个工具的嵌套调用参数位置。带此元数据的工具不能直接执行，
// 必须由分发器解析出目标工具后走目标工具的风险门控与审计。
type NestedSpec struct {
	NameArg string // 目标工具名参数（如 "name"）
	ArgsArg string // 目标工具参数对象（如 "arguments"）
}

// ActionName 读取域工具的 action 参数。
func (t *Tool) ActionName(args map[string]any) string {
	v, _ := args["action"].(string)
	return strings.TrimSpace(v)
}

// ActionSpecFor 返回某个 action 的风险定义；域工具必须命中，未知 action 直接拒绝。
func (t *Tool) ActionSpecFor(action string) (ActionSpec, bool) {
	return ResolveActionSpec(t.Actions, t.Mutating, action)
}

// ResolveActionSpec 供 MCP Server 与内置 Agent 共用同一套动作风险解析。
func ResolveActionSpec(actions map[string]ActionSpec, mutating bool, action string) (ActionSpec, bool) {
	if len(actions) == 0 {
		return ActionSpec{Mutating: mutating, Scope: scopeFor(mutating)}, true
	}
	if action == "" {
		return ActionSpec{}, false
	}
	spec, ok := actions[action]
	if !ok {
		return ActionSpec{}, false
	}
	if spec.Scope == "" {
		spec.Scope = scopeFor(spec.Mutating || spec.Destructive)
	}
	if spec.Destructive {
		spec.Scope = "admin"
	}
	return spec, true
}

func scopeFor(mutating bool) string {
	if mutating {
		return "write"
	}
	return "read"
}

// IsReadOnly 工具是否完全只读（用于 tools/list annotations）。
// 嵌套调用工具（call_tool）本身不能声明为只读：目标动作可能是写操作。
func (t *Tool) IsReadOnly() bool {
	if t.Nested != nil {
		return false
	}
	if len(t.Actions) == 0 {
		return !t.Mutating
	}
	for _, a := range t.Actions {
		if a.Mutating || a.Destructive {
			return false
		}
	}
	return true
}

// HasDestructive 工具是否含危险动作。
func (t *Tool) HasDestructive() bool {
	if len(t.Actions) == 0 {
		return false
	}
	for _, a := range t.Actions {
		if a.Destructive {
			return true
		}
	}
	return false
}

// Caller MCP 调用方（API Key 身份与作用域）。
type Caller struct {
	KeyID   uint
	KeyName string
	Scope   string // read | write | admin
}

type callerCtxKey struct{}

func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerCtxKey{}, c)
}

func CallerFrom(ctx context.Context) Caller {
	c, _ := ctx.Value(callerCtxKey{}).(Caller)
	return c
}

// AuditEvent 每次 tools/call 的审计事件（由 httpapi 落 AuditLog）。
type AuditEvent struct {
	Caller   Caller
	Tool     string
	Action   string
	Args     map[string]any
	Via      string // 嵌套调用来源（如 call_tool）；普通调用为空
	Denied   bool
	Reason   string
	IsError  bool
	Duration time.Duration
}

// Content MCP tools/call 内容块：text 或 image（base64 + mimeType，MCP 规范字段）。
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// ToolResult 一次工具调用的结构化结果。
type ToolResult struct {
	Content []Content
	IsError bool
}

// Call 执行工具（无调用方 context；网络型工具请走 CallCtx）。
func (t *Tool) Call(args map[string]any) (*ToolResult, error) {
	return t.CallCtx(context.Background(), args)
}

// CallCtx 执行工具，优先使用带 context 的处理器；Handler 错误也转成 isError 文本。
func (t *Tool) CallCtx(ctx context.Context, args map[string]any) (*ToolResult, error) {
	if t.CtxRichHandler != nil {
		out, err := t.CtxRichHandler(ctx, args)
		if out == nil && err == nil {
			out = &ToolResult{Content: []Content{{Type: "text", Text: ""}}}
		}
		return out, err
	}
	if t.CtxHandler != nil {
		text, err := t.CtxHandler(ctx, args)
		if err != nil {
			return handlerErrorResult(text, err), nil
		}
		return &ToolResult{Content: []Content{{Type: "text", Text: text}}}, nil
	}
	if t.RichHandler != nil {
		out, err := t.RichHandler(args)
		if out == nil && err == nil {
			out = &ToolResult{Content: []Content{{Type: "text", Text: ""}}}
		}
		return out, err
	}
	if t.Handler == nil {
		return &ToolResult{Content: []Content{{Type: "text", Text: "工具未实现: " + t.Name}}, IsError: true}, nil
	}
	out, err := t.Handler(args)
	if err != nil {
		return handlerErrorResult(out, err), nil
	}
	return &ToolResult{Content: []Content{{Type: "text", Text: out}}}, nil
}

// handlerErrorResult 把处理器错误转成模型可读的 isError 文本。
func handlerErrorResult(out string, err error) *ToolResult {
	if out != "" {
		out = strings.TrimSpace(out + "\n错误: " + err.Error())
	} else {
		out = "错误: " + err.Error()
	}
	return &ToolResult{Content: []Content{{Type: "text", Text: out}}, IsError: true}
}

type Registry struct {
	mu sync.RWMutex
	// tools 是权威工具表：tools/list、expand_tools、组清单都只看它。
	tools map[string]*Tool
	// aliases 旧工具名 → 现工具（可带预设参数）。插件改名（如 cronjobs_cronjobs_list →
	// cronjobs_list）或把单工具收敛成 action 工具（dbadmin_list_connections →
	// dbadmin_query{action:connections}）后，外接客户端按旧名直调仍然可用；
	// 别名不进 tools/list，也不出现在 expand_tools 清单。
	aliases map[string]AliasSpec
}

// AliasSpec 旧工具名的兼容入口：解析到 Target，并合并 Defaults 参数
// （调用方显式传的同名参数优先）。
type AliasSpec struct {
	Target   string
	Defaults map[string]any
}

func NewRegistry() *Registry {
	return &Registry{tools: map[string]*Tool{}, aliases: map[string]AliasSpec{}}
}

func (r *Registry) Register(t *Tool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[t.Name]; ok {
		return fmt.Errorf("MCP 工具重名: %s", t.Name)
	}
	r.tools[t.Name] = t
	return nil
}

// Replace 原子替换一组工具：remove 为要移除的旧工具名，add 为新工具表。
// 先校验新工具名不与「remove 之外」的现有工具冲突，也不在 add 内重名；
// 任何冲突则整体不生效（返回错误），避免刷新中途把旧工具删掉却装不上新工具。
func (r *Registry) Replace(remove []string, add []*Tool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	removing := make(map[string]bool, len(remove))
	for _, name := range remove {
		removing[name] = true
	}
	adding := make(map[string]bool, len(add))
	for _, t := range add {
		if t == nil || t.Name == "" {
			return fmt.Errorf("MCP 工具为空或缺少名称")
		}
		if adding[t.Name] {
			return fmt.Errorf("MCP 工具重名: %s", t.Name)
		}
		adding[t.Name] = true
		if _, ok := r.tools[t.Name]; ok && !removing[t.Name] {
			return fmt.Errorf("MCP 工具重名: %s", t.Name)
		}
	}
	for name := range removing {
		delete(r.tools, name)
	}
	for _, t := range add {
		r.tools[t.Name] = t
	}
	return nil
}

// RegisterAlias 注册旧工具名别名：按旧名直调等价于调 Target（并补 Defaults 参数）。
// 仅用于兼容改名/收敛后的外部调用方，别名不会出现在任何工具清单里。
func (r *Registry) RegisterAlias(oldName string, spec AliasSpec) {
	if oldName == "" || oldName == spec.Target {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[oldName]; ok {
		return // 真名优先，别名不覆盖
	}
	r.aliases[oldName] = spec
}

func (r *Registry) UnregisterByOwner(owner string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range r.tools {
		if v.Owner == owner {
			delete(r.tools, k)
		}
	}
	for old, spec := range r.aliases {
		if _, ok := r.tools[spec.Target]; !ok {
			delete(r.aliases, old)
		}
	}
}

func (r *Registry) List() []*Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Tool, 0, len(r.tools))
	for _, v := range r.tools {
		out = append(out, v)
	}
	return out
}

// Resolve 解析工具名：返回目标工具与合并后的参数。
// 命中别名时补上 Defaults（调用方显式传的同名参数优先），审计与门控都用目标工具。
func (r *Registry) Resolve(name string, args map[string]any) (*Tool, map[string]any) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if t, ok := r.tools[name]; ok {
		return t, args
	}
	spec, ok := r.aliases[name]
	if !ok {
		return nil, nil
	}
	t := r.tools[spec.Target]
	if t == nil {
		return nil, nil
	}
	if len(spec.Defaults) == 0 {
		return t, args
	}
	merged := make(map[string]any, len(args)+len(spec.Defaults))
	for k, v := range spec.Defaults {
		merged[k] = v
	}
	for k, v := range args {
		merged[k] = v
	}
	return t, merged
}

// Get 按工具名取工具（含别名解析）；只关心「这个工具是否存在/风险如何」时用它。
func (r *Registry) Get(name string) *Tool {
	t, _ := r.Resolve(name, nil)
	return t
}

// ---- Streamable HTTP（JSON-RPC 2.0，手写最小实现）----

type rpcRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      any            `json:"id"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type Server struct {
	reg   *Registry
	audit func(AuditEvent)
	// allowDestructive 与内置运维 Agent「自动处置」模式同一开关（AI 设置里的
	// 「允许自动执行危险动作」，默认关闭）。未注入时按关闭处理。
	allowDestructive func() bool
}

func NewServer(reg *Registry) *Server { return &Server{reg: reg} }

// SetAudit 注入审计回调（由装配层写入 AuditLog；未设置时静默）。
func (s *Server) SetAudit(fn func(AuditEvent)) { s.audit = fn }

// SetAllowDestructive 注入危险动作放行开关（读取内置运维 Agent 的 AllowDestructive 配置）。
func (s *Server) SetAllowDestructive(fn func() bool) { s.allowDestructive = fn }

// Handler 挂载到 /mcp（API Key 鉴权由外层中间件负责）。
func (s *Server) Handler() http.HandlerFunc {
	return s.serveHTTP
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	// MCP 客户端通常不带语言；带 X-ZJPanel-Locale/Accept-Language 时按它输出本地化描述，
	// 否则按全局兜底英文（工具名/参数名/协议结构不变）。
	// 注意：MCP 是外部消费方，不能改写面板语言偏好 / 后台任务语言（不调 SetLastSeen）。
	loc := i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte("MCP: only POST supported (streamable http, json response)"))
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: nil, Error: &rpcError{Code: -32700, Message: "解析错误"}})
		return
	}
	// 通知类（无 id）：202 空响应
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		proto := "2025-03-26"
		if req.Params != nil {
			if p, ok := req.Params["protocolVersion"].(string); ok && p != "" {
				proto = p
			}
		}
		res := map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "ZJPanel", "version": buildinfo.Version},
		}
		// 插件工具按组收纳：把折叠清单随 initialize 下发。instructions 是 MCP 原生字段，
		// 支持读取的客户端可直接看到组 key 与 expand_tools / call_tool 的用法；
		// 不读取该字段的客户端仍可经 expand_tools 无参调用实时拿到组清单。
		if ins := BuildGroupPromptLocalized(s.reg, loc); ins != "" {
			res["instructions"] = ins
		}
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res})
	case "notifications/initialized", "initialized":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		tools := []map[string]any{}
		for _, t := range s.reg.VisibleToolsLocalized(loc) {
			schema := t.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": schema,
				"annotations": map[string]any{
					"readOnlyHint":    t.IsReadOnly(),
					"destructiveHint": t.HasDestructive(),
					"idempotentHint":  false,
					"openWorldHint":   false,
				},
			})
		}
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": tools}})
	case "tools/call":
		name, _ := req.Params["name"].(string)
		args, _ := req.Params["arguments"].(map[string]any)
		caller := CallerFrom(r.Context())
		if caller.Scope == "" {
			caller.Scope = "read" // 未识别身份默认只读，避免直挂 Handler 时越权
		}
		tool, callArgs := s.reg.Resolve(name, args)
		if tool == nil {
			s.auditCall(AuditEvent{Caller: caller, Tool: name, Args: args,
				Denied: true, Reason: "工具不存在"})
			writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": "工具不存在: " + name}},
				"isError": true,
			}})
			return
		}
		out, ev := s.invokeCtx(r.Context(), caller, tool, callArgs)
		s.auditCall(ev)
		content := make([]map[string]any, 0, len(out.Content))
		for _, c := range out.Content {
			if c.Type == "image" {
				content = append(content, map[string]any{"type": "image", "data": c.Data, "mimeType": c.MimeType})
				continue
			}
			content = append(content, map[string]any{"type": "text", "text": c.Text})
		}
		result := map[string]any{"content": content}
		if out.IsError {
			result["isError"] = true
		}
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
	default:
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "未知方法: " + req.Method}})
	}
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// invoke 执行一次工具调用（无调用方 context，仅测试/兼容入口）。
func (s *Server) invoke(caller Caller, tool *Tool, args map[string]any) (*ToolResult, AuditEvent) {
	return s.invokeCtx(context.Background(), caller, tool, args)
}

// invokeCtx 执行一次工具调用：嵌套调用（call_tool）先解析目标工具，再把动作风险、
// API Key 作用域与审计落到目标工具上，避免经统一入口绕过门控。
func (s *Server) invokeCtx(ctx context.Context, caller Caller, tool *Tool, args map[string]any) (*ToolResult, AuditEvent) {
	started := time.Now()
	ev := AuditEvent{Caller: caller, Tool: tool.Name, Action: tool.ActionName(args), Args: args}
	target, targetArgs := tool, args
	if tool.Nested != nil {
		nested, innerArgs, err := ResolveNested(s.reg, args)
		if err != nil {
			ev.Denied = true
			ev.Reason = err.Error()
			ev.Duration = time.Since(started)
			return toolErrorResult("错误: " + err.Error()), ev
		}
		target, targetArgs = nested, innerArgs
		ev.Tool = target.Name
		ev.Action = target.ActionName(targetArgs)
		ev.Args = targetArgs
		ev.Via = tool.Name
	}
	spec, ok := target.ActionSpecFor(ev.Action)
	if !ok {
		ev.Denied = true
		ev.Reason = "未知 action"
		ev.Duration = time.Since(started)
		return toolErrorResult("错误: 未知 action: " + ev.Action + "（可用: " + strings.Join(toolActionNames(target), ", ") + "）"), ev
	}
	allowDestructive := s.allowDestructive != nil && s.allowDestructive()
	if reason := checkScope(caller.Scope, spec, allowDestructive); reason != "" {
		ev.Denied = true
		ev.Reason = reason
		ev.Duration = time.Since(started)
		return toolErrorResult("错误: " + reason), ev
	}
	out, err := target.CallCtx(ctx, targetArgs)
	if err != nil {
		out = toolErrorResult("错误: " + err.Error())
	}
	if out == nil {
		out = toolErrorResult("")
	}
	ev.IsError = out.IsError
	ev.Duration = time.Since(started)
	return out, ev
}

func toolErrorResult(text string) *ToolResult {
	return &ToolResult{Content: []Content{{Type: "text", Text: text}}, IsError: true}
}

func (s *Server) auditCall(ev AuditEvent) {
	if s.audit != nil {
		s.audit(ev)
	}
}

func toolActionNames(t *Tool) []string {
	if len(t.Actions) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.Actions))
	for k := range t.Actions {
		out = append(out, k)
	}
	return out
}

// checkScope 按 Key 作用域与动作风险做门控；返回空字符串表示允许。
// 外部 MCP 与内置运维 Agent 的「自动处置」模式同口径：普通处置直接执行；
// 危险动作（删除/恢复/防火墙 apply 等）只有全局开关「允许自动执行危险动作」打开时才放行，
// 默认关闭。key 作用域边界保持不变。
func checkScope(scope string, spec ActionSpec, allowDestructive bool) string {
	switch scope {
	case "admin":
		if spec.Destructive && !allowDestructive {
			return "危险操作已被拦截：「自动处置」默认禁止危险动作（删除/恢复/防火墙应用等）。请在 AI 设置中显式开启「允许自动执行危险动作」后再试（建议先用只读工具确认影响）"
		}
		return ""
	case "write":
		if spec.Destructive || spec.Scope == "admin" {
			return "当前 API Key 为 write 作用域，不能执行危险操作；请使用 admin Key"
		}
		return ""
	case "read":
		if spec.Mutating || spec.Destructive || spec.Scope == "write" || spec.Scope == "admin" {
			return "当前 API Key 为 read 作用域，只能读取；请使用 write/admin Key"
		}
		return ""
	default:
		return "未知 API Key 作用域，已按只读拒绝"
	}
}

// ---- API Key 鉴权 ----

// ValidateKey 校验 X-Api-Key / Authorization: Bearer；返回 key 明文（供查库比对）。
func ValidateKey(r *http.Request) string {
	if k := r.Header.Get("X-Api-Key"); k != "" {
		return k
	}
	auth := r.Header.Get("Authorization")
	if len(auth) > 8 && (auth[:7] == "Bearer " || auth[:7] == "bearer ") {
		return auth[7:]
	}
	return ""
}

var _ = pkg.RandomHex
