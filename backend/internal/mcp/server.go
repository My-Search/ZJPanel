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
	Owner       string // core | pluginId
	// Mutating 标记处置类（改变系统状态）的工具：AI 运维智能体在「仅观察」模式下
	// 从工具表剔除、在「执行前确认」模式下拦截挂起（确认后才执行）。普通 MCP 调用不受影响。
	Mutating bool
	// Category 工具分类（site/app/cert/host/firewall/backup/...），用于 UI 分组与提示词。
	Category string
	// Actions 域级工具的分动作风险；为空时按 Mutating 单动作处理。
	Actions map[string]ActionSpec
	// Legacy 旧工具兼容入口：/mcp 仍暴露，内置 Agent 不再注入。
	Legacy bool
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
func (t *Tool) IsReadOnly() bool {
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

// Call 执行工具（优先 RichHandler），统一返回结构化结果；Handler 错误也转成 isError 文本。
func (t *Tool) Call(args map[string]any) (*ToolResult, error) {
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
		if out != "" {
			out = strings.TrimSpace(out + "\n错误: " + err.Error())
		} else {
			out = "错误: " + err.Error()
		}
		return &ToolResult{Content: []Content{{Type: "text", Text: out}}, IsError: true}, nil
	}
	return &ToolResult{Content: []Content{{Type: "text", Text: out}}}, nil
}

type Registry struct {
	mu    sync.RWMutex
	tools map[string]*Tool
}

func NewRegistry() *Registry { return &Registry{tools: map[string]*Tool{}} }

func (r *Registry) Register(t *Tool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[t.Name]; ok {
		return fmt.Errorf("MCP 工具重名: %s", t.Name)
	}
	r.tools[t.Name] = t
	return nil
}

func (r *Registry) UnregisterByOwner(owner string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range r.tools {
		if v.Owner == owner {
			delete(r.tools, k)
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

func (r *Registry) Get(name string) *Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tools[name]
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
}

func NewServer(reg *Registry) *Server { return &Server{reg: reg} }

// SetAudit 注入审计回调（由装配层写入 AuditLog；未设置时静默）。
func (s *Server) SetAudit(fn func(AuditEvent)) { s.audit = fn }

// Handler 挂载到 /mcp（API Key 鉴权由外层中间件负责）。
func (s *Server) Handler() http.HandlerFunc {
	return s.serveHTTP
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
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
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "ZJPanel", "version": buildinfo.Version},
		}})
	case "notifications/initialized", "initialized":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		tools := []map[string]any{}
		for _, t := range s.reg.List() {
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
		tool := s.reg.Get(name)
		if tool == nil {
			writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": "工具不存在: " + name}},
				"isError": true,
			}})
			return
		}
		caller := CallerFrom(r.Context())
		if caller.Scope == "" {
			caller.Scope = "read" // 未识别身份默认只读，避免直挂 Handler 时越权
		}
		action := tool.ActionName(args)
		started := time.Now()
		spec, actionOK := tool.ActionSpecFor(action)
		if !actionOK {
			s.auditCall(AuditEvent{Caller: caller, Tool: name, Action: action, Args: args,
				Denied: true, Reason: "未知 action", Duration: time.Since(started)})
			writeToolError(w, req.ID, "未知 action: "+action+"（可用: "+strings.Join(toolActionNames(tool), ", ")+"）")
			return
		}
		if reason := checkScope(caller.Scope, spec, args); reason != "" {
			s.auditCall(AuditEvent{Caller: caller, Tool: name, Action: action, Args: args,
				Denied: true, Reason: reason, Duration: time.Since(started)})
			writeToolError(w, req.ID, reason)
			return
		}
		out, err := tool.Call(args)
		if err != nil {
			out = &ToolResult{Content: []Content{{Type: "text", Text: "错误: " + err.Error()}}, IsError: true}
		}
		s.auditCall(AuditEvent{Caller: caller, Tool: name, Action: action, Args: args,
			IsError: out.IsError, Duration: time.Since(started)})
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

func writeToolError(w http.ResponseWriter, id any, msg string) {
	writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{
		"content": []map[string]any{{"type": "text", "text": "错误: " + msg}},
		"isError": true,
	}})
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
func checkScope(scope string, spec ActionSpec, args map[string]any) string {
	switch scope {
	case "admin":
		if spec.Destructive && !boolArg(args["confirm"]) {
			return "危险操作需要显式 confirm=true（并建议先用 dryRun/read 确认影响）"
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

func boolArg(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	default:
		return false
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
