package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/opsagent"
	"zjpanel/backend/internal/pkg"
)

// mcpKeyHarness 装配 /mcp 与 /api/mcp 路由所需的最小运行态（内存库 + 已登录会话 + 注册表 + opsagent）。
type mcpKeyHarness struct {
	t       *testing.T
	s       *Server
	r       *gin.Engine
	cookies []*http.Cookie
	wipe    atomic.Int32 // 合成的危险动作被真正执行的次数
}

// newMCPKeyHarness 走真实路由装配 registerMCPRoutes（API Key 鉴权、审计、域工具与内置能力注册都按生产路径生效）。
func newMCPKeyHarness(t *testing.T) *mcpKeyHarness {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.ApiKey{}, &model.AuditLog{}, &model.Setting{}, &model.OpsAgentMemory{}, &model.OpsAgentKnowledge{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	auth := middleware.NewAuth(func(uint) (string, bool) { return pkg.PwFingerprint("fp"), true })
	r.POST("/test-login", func(c *gin.Context) { auth.Login(c, 1, "admin", "fp") })
	reg := mcp.NewRegistry()
	s := &Server{db: db, r: r, auth: auth, MCPReg: reg, MCPSrv: mcp.NewServer(reg)}
	s.OpsAgent = opsagent.New(db, nil, nil, nil, reg, nil, nil, nil, t.TempDir())
	// 与 routes.go 相同的装配顺序：先挂 /mcp 路由与 API Key 鉴权，再注册核心/域工具与内置能力。
	s.registerMCPRoutes()
	s.registerMCPTools()

	// 登录一次并记下会话 cookie（后续管理 API 请求复用，不重复走登录）。
	loginRec := httptest.NewRecorder()
	r.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/test-login", nil))
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("登录未签发 cookie")
	}

	h := &mcpKeyHarness{t: t, s: s, r: r, cookies: cookies}
	// 合成一个带「危险动作」的域工具：真实域工具的处理器依赖大量运行态服务，
	// 这里只验证 /mcp 的 API Key 鉴权 → 作用域 / 危险动作开关门控 → 执行 → 审计整条链路。
	if err := reg.Register(&mcp.Tool{
		Name: "demo_admin", Owner: "core", Category: "demo",
		Description: "测试用域工具：action=wipe 为危险动作",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":  map[string]any{"type": "string", "enum": []string{"wipe"}},
				"confirm": map[string]any{"type": "boolean"},
			},
			"required": []string{"action"},
		},
		Actions: map[string]mcp.ActionSpec{
			"wipe": {Mutating: true, Destructive: true, Scope: "admin", Desc: "销毁"},
		},
		Handler: func(args map[string]any) (string, error) {
			h.wipe.Add(1)
			return `{"ok":true}`, nil
		},
	}); err != nil {
		t.Fatalf("注册测试工具失败: %v", err)
	}
	// 模拟启用的插件工具（plugin:<id> 收纳组）：外部客户端需先 expand_tools 展开、再 call_tool 调用。
	if err := reg.Register(&mcp.Tool{
		Name: "browser_admin", Owner: "browser", Category: "browser",
		Group: "plugin:browser", GroupLabel: "Agent 浏览器", GroupSummary: "浏览器管理",
		Description: "测试用插件工具",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string"},
		}},
		Handler: func(args map[string]any) (string, error) {
			return `{"ok":true,"via":"plugin"}`, nil
		},
	}); err != nil {
		t.Fatalf("注册插件组测试工具失败: %v", err)
	}
	return h
}

// adminRequest 带登录 cookie 发 JSON 请求（走真实路由引擎）。
func (h *mcpKeyHarness) adminRequest(method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range h.cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.r.ServeHTTP(w, req)
	return w
}

// createKey 通过 POST /api/mcp/keys 创建 Key，并校验作用域按请求落库。
func (h *mcpKeyHarness) createKey(name, scope string) (uint, string) {
	h.t.Helper()
	w := h.adminRequest(http.MethodPost, "/api/mcp/keys", map[string]any{"name": name, "scope": scope})
	if w.Code != http.StatusOK {
		h.t.Fatalf("创建 Key 失败 %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID    uint   `json:"id"`
		Scope string `json:"scope"`
		Key   string `json:"key"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || !strings.HasPrefix(resp.Key, "zjp_") {
		h.t.Fatalf("创建 Key 返回异常: %s", w.Body.String())
	}
	if resp.Scope != scope {
		h.t.Fatalf("Key 作用域不符: got %s want %s", resp.Scope, scope)
	}
	return resp.ID, resp.Key
}

// setAgentConfig 写内置运维 Agent 配置（与 AI 设置页同一落库位置），
// 用于切换与外部 MCP 共用的「允许自动执行危险动作 / 允许在主机上执行任意命令」开关。
func (h *mcpKeyHarness) setAgentConfig(cfg map[string]any) {
	h.t.Helper()
	raw, _ := json.Marshal(cfg)
	var rec model.Setting
	err := h.s.db.Where("key = ?", "opsagent.config").First(&rec).Error
	if err != nil {
		rec = model.Setting{Key: "opsagent.config", Value: string(raw)}
		if err := h.s.db.Create(&rec).Error; err != nil {
			h.t.Fatalf("写 opsagent 配置失败: %v", err)
		}
		return
	}
	if err := h.s.db.Model(&model.Setting{}).Where("key = ?", "opsagent.config").Update("value", string(raw)).Error; err != nil {
		h.t.Fatalf("更新 opsagent 配置失败: %v", err)
	}
}

type mcpRPCEnvelope struct {
	Result struct {
		ProtocolVersion string `json:"protocolVersion"`
		Tools           []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// mcpRPC 以外部 MCP 客户端身份调用 /mcp（X-Api-Key 鉴权）。
func (h *mcpKeyHarness) mcpRPC(key, method string, params any) (mcpRPCEnvelope, string) {
	h.t.Helper()
	payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		payload["params"] = params
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", key)
	w := httptest.NewRecorder()
	h.r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		h.t.Fatalf("/mcp %s 请求被拒 %d: %s", method, w.Code, w.Body.String())
	}
	var env mcpRPCEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		h.t.Fatalf("/mcp %s 响应不是 JSON-RPC: %v body=%s", method, err, w.Body.String())
	}
	if env.Error != nil {
		h.t.Fatalf("/mcp %s 返回 JSON-RPC 错误 %d: %s", method, env.Error.Code, env.Error.Message)
	}
	text := ""
	if len(env.Result.Content) > 0 {
		text = env.Result.Content[0].Text
	}
	return env, text
}

// callTool 以外部 MCP 客户端身份调一次 tools/call，返回是否 isError 与文本结果。
func (h *mcpKeyHarness) callTool(key, tool string, args map[string]any) (bool, string) {
	h.t.Helper()
	params := map[string]any{"name": tool}
	if args != nil {
		params["arguments"] = args
	}
	env, text := h.mcpRPC(key, "tools/call", params)
	return env.Result.IsError, text
}

// 外部 MCP 的完整形态：admin Key + AI 设置开启「允许自动执行危险动作」后，
// 工具列表里能看到全部面板工具与内置运维能力（只排除 todo_write/ask_user），
// 危险动作与内置 Agent 自动处置同口径直接执行并照常落审计；
// 开关默认关闭时危险动作被拦截（不再有 confirm 后门）。
func TestMCPExternalExposesBuiltinToolsAndDisposes(t *testing.T) {
	h := newMCPKeyHarness(t)
	_, key := h.createKey("external-agent", "admin")

	// 1) 握手正常返回协议版本。
	env, _ := h.mcpRPC(key, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	if env.Result.ProtocolVersion != "2025-03-26" {
		t.Fatalf("initialize 未回传协议版本: %+v", env.Result)
	}

	// 2) tools/list：核心/域工具 + 内置运维能力直接可见可调用；只有 todo_write / ask_user 不可见。
	env, _ = h.mcpRPC(key, "tools/list", nil)
	names := map[string]bool{}
	for _, tool := range env.Result.Tools {
		names[tool.Name] = true
	}
	for _, want := range append([]string{
		mcp.ExpandToolsName, mcp.CallToolName,
		"read_file", "demo_admin",
	}, externalBuiltinToolNames...) {
		if !names[want] {
			t.Errorf("/mcp tools/list 缺少应可见工具: %s", want)
		}
	}
	for _, grouped := range []string{"app_admin", "site_admin", "host_admin", "firewall_admin"} {
		if names[grouped] {
			t.Errorf("大型域工具应收纳进组，不应出现在 /mcp tools/list: %s", grouped)
		}
	}
	for _, forbidden := range agentOnlyToolNames {
		if names[forbidden] {
			t.Errorf("/mcp tools/list 不应暴露会话交互专用工具: %s", forbidden)
		}
	}
	// 插件收纳组工具不出现在 tools/list（需先展开再调用）。
	if names["browser_admin"] {
		t.Fatal("/mcp tools/list 不应直接列出收纳组工具 browser_admin")
	}

	// 2.1) 面板管理 API 的工具清单（MCP 页展示的数据源）同样只排除 todo_write / ask_user。
	uiResp := h.adminRequest(http.MethodGet, "/api/mcp/tools", nil)
	if uiResp.Code != http.StatusOK {
		t.Fatalf("GET /api/mcp/tools 失败 %d: %s", uiResp.Code, uiResp.Body.String())
	}
	var uiTools []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(uiResp.Body.Bytes(), &uiTools); err != nil {
		t.Fatalf("/api/mcp/tools 返回异常: %v", err)
	}
	uiNames := map[string]bool{}
	for _, tool := range uiTools {
		uiNames[tool.Name] = true
	}
	for _, forbidden := range agentOnlyToolNames {
		if uiNames[forbidden] {
			t.Errorf("/api/mcp/tools 不应列出会话交互专用工具: %s", forbidden)
		}
	}
	for _, want := range append([]string{"app_admin", mcp.ExpandToolsName, "browser_admin"}, externalBuiltinToolNames...) {
		if !uiNames[want] {
			t.Errorf("/api/mcp/tools 缺少工具: %s", want)
		}
	}

	// 2.2) expand_tools() 无参：列出可展开的插件组（核心工具与内置能力已直接可见，不在清单里）。
	_, text := h.callTool(key, mcp.ExpandToolsName, nil)
	var groupList struct {
		OK     bool `json:"ok"`
		Groups []struct {
			Key       string `json:"key"`
			ToolCount int    `json:"toolCount"`
		} `json:"groups"`
	}
	if err := json.Unmarshal([]byte(text), &groupList); err != nil || !groupList.OK {
		t.Fatalf("expand_tools() 返回异常: err=%v text=%s", err, text)
	}
	foundPlugin := false
	for _, g := range groupList.Groups {
		if g.Key == "core" {
			t.Fatalf("核心工具已在 tools/list，expand_tools() 不应再要求展开 core: %s", text)
		}
		if g.Key == "plugin:browser" && g.ToolCount == 1 {
			foundPlugin = true
		}
	}
	if !foundPlugin {
		t.Fatalf("expand_tools() 应列出启用的插件组 plugin:browser: %s", text)
	}

	_, siteText := h.callTool(key, mcp.ExpandToolsName, map[string]any{"group": "site"})
	if !strings.Contains(siteText, "site_admin") {
		t.Fatalf("expand_tools(site) 应返回收纳组内的 site_admin: %s", siteText)
	}

	// 2.3) expand_tools(group=plugin:browser)：拿到插件工具的名称 / 说明 / 输入 schema。
	_, text = h.callTool(key, mcp.ExpandToolsName, map[string]any{"group": "plugin:browser"})
	var groupDetail struct {
		OK    bool `json:"ok"`
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(text), &groupDetail); err != nil || !groupDetail.OK || len(groupDetail.Tools) != 1 ||
		groupDetail.Tools[0].Name != "browser_admin" || groupDetail.Tools[0].InputSchema == nil {
		t.Fatalf("展开插件组应返回 browser_admin 完整定义: %s", text)
	}

	// 2.4) call_tool 调用展开后的插件工具。
	if isErr, text := h.callTool(key, mcp.CallToolName, map[string]any{
		"name": "browser_admin", "arguments": map[string]any{"action": "status"},
	}); isErr || !strings.Contains(text, `"via":"plugin"`) {
		t.Fatalf("call_tool 应能调用插件组工具: isErr=%v text=%s", isErr, text)
	}

	// 3) expand_tools(group=all)：显式展开拿到全部已注册工具定义（含内置运维能力），仍只排除 todo_write/ask_user。
	_, text = h.callTool(key, mcp.ExpandToolsName, map[string]any{"group": "all"})
	var expanded struct {
		OK    bool `json:"ok"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(text), &expanded); err != nil || !expanded.OK {
		t.Fatalf("expand_tools(all) 返回异常: err=%v text=%s", err, text)
	}
	expandedNames := map[string]bool{}
	for _, tool := range expanded.Tools {
		expandedNames[tool.Name] = true
	}
	for _, forbidden := range agentOnlyToolNames {
		if expandedNames[forbidden] {
			t.Errorf("expand_tools(all) 不应列出会话交互专用工具: %s", forbidden)
		}
	}
	for _, want := range append([]string{"demo_admin", "app_admin"}, externalBuiltinToolNames...) {
		if !expandedNames[want] {
			t.Errorf("expand_tools(all) 缺少工具定义: %s", want)
		}
	}

	// 4) 自动处置与内置 Agent 同口径：默认（未开启「允许自动执行危险动作」）危险动作被拦截，
	//    传 confirm=true 也不行；开关打开后直调与经 call_tool 中转都直接执行并照常落审计。
	if isErr, text := h.callTool(key, "demo_admin", map[string]any{"action": "wipe"}); !isErr || !strings.Contains(text, "允许自动执行危险动作") || h.wipe.Load() != 0 {
		t.Fatalf("默认应拦截危险动作并提示到 AI 设置开启开关: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	if isErr, text := h.callTool(key, "demo_admin", map[string]any{"action": "wipe", "confirm": true}); !isErr || h.wipe.Load() != 0 {
		t.Fatalf("confirm=true 不应再作为绕过开关的后门: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	h.setAgentConfig(map[string]any{"defenseMode": "observe", "allowDestructive": true})
	if isErr, text := h.callTool(key, "demo_admin", map[string]any{"action": "wipe"}); isErr || h.wipe.Load() != 1 {
		t.Fatalf("开启「允许自动执行危险动作」后直调危险动作应放行: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	if isErr, text := h.callTool(key, mcp.CallToolName, map[string]any{
		"name": "demo_admin", "arguments": map[string]any{"action": "wipe"},
	}); isErr || h.wipe.Load() != 2 {
		t.Fatalf("开启后经 call_tool 中转应放行危险动作: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	var called, via int64
	h.s.db.Model(&model.AuditLog{}).Where("action = ? AND detail LIKE ?", "mcp.tool.call", "%tool=demo_admin%").Count(&called)
	h.s.db.Model(&model.AuditLog{}).Where("action = ? AND detail LIKE ? AND detail LIKE ?", "mcp.tool.call", "%tool=demo_admin%", "%via=call_tool%").Count(&via)
	if called != 2 || via != 1 {
		t.Fatalf("放行的危险动作应照常落审计: demo_admin 共 2 条 got=%d，其中经 call_tool 中转的 got=%d", called, via)
	}

	// 5) 新暴露的内置能力对外部 MCP 真实可用（无会话）：记忆读写、知识库检索、子代理列表、后台任务查询。
	if isErr, text := h.callTool(key, "memory_save", map[string]any{"key": "ext.test.key", "content": "外部 MCP 写入的长期记忆"}); isErr || !strings.Contains(text, "已保存") {
		t.Fatalf("memory_save 应可用: isErr=%v text=%s", isErr, text)
	}
	if isErr, text := h.callTool(key, "memory_search", map[string]any{"query": "ext.test.key"}); isErr || !strings.Contains(text, "ext.test.key") {
		t.Fatalf("memory_search 应能搜到刚写入的记忆: isErr=%v text=%s", isErr, text)
	}
	if isErr, text := h.callTool(key, "memory_forget", map[string]any{"key": "ext.test.key"}); isErr {
		t.Fatalf("memory_forget 应可用: isErr=%v text=%s", isErr, text)
	}
	if isErr, text := h.callTool(key, "kb_search", map[string]any{"query": "任意"}); isErr {
		t.Fatalf("kb_search 应可用: isErr=%v text=%s", isErr, text)
	}
	if isErr, text := h.callTool(key, "subagent_list", nil); isErr || !strings.Contains(text, "子代理") {
		t.Fatalf("subagent_list 应可用: isErr=%v text=%s", isErr, text)
	}
	if isErr, text := h.callTool(key, "await", nil); isErr || !strings.Contains(text, "后台任务") {
		t.Fatalf("await 应可用（无任务时给出提示）: isErr=%v text=%s", isErr, text)
	}
	if isErr, text := h.callTool(key, "cancel", nil); isErr || !strings.Contains(text, "后台任务") {
		t.Fatalf("cancel 应可用（无任务时给出提示）: isErr=%v text=%s", isErr, text)
	}
	// host_exec 仍受 AI 设置「允许在主机上执行任意命令」总开关约束（默认关）。
	if isErr, text := h.callTool(key, "host_exec", map[string]any{"command": "echo hi"}); !strings.Contains(text, "允许 Agent 在主机上执行任意命令") {
		t.Fatalf("默认未开 SSH 执行开关时 host_exec 应被拒绝: isErr=%v text=%s", isErr, text)
	}
}

// 危险动作门控只跟全局「允许自动执行危险动作」开关与本 Key 作用域挂钩：
// 开关即时生效；作用域边界不被开关放宽（write/read 仍不能执行危险动作）。
func TestMCPDestructiveGateFollowsSettingAndScope(t *testing.T) {
	h := newMCPKeyHarness(t)
	_, adminKey := h.createKey("admin-manual", "admin")

	// 默认关闭：admin 的危险动作被拦截并记录 denied 审计。
	if isErr, text := h.callTool(adminKey, "demo_admin", map[string]any{"action": "wipe"}); !isErr {
		t.Fatalf("默认应拦截危险动作: text=%s", text)
	}
	// 开启后立即放行。
	h.setAgentConfig(map[string]any{"defenseMode": "observe", "allowDestructive": true})
	if isErr, text := h.callTool(adminKey, "demo_admin", map[string]any{"action": "wipe"}); isErr || h.wipe.Load() != 1 {
		t.Fatalf("开启开关后应放行: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	// 关闭后立即恢复拦截。
	h.setAgentConfig(map[string]any{"defenseMode": "observe", "allowDestructive": false})
	if isErr, text := h.callTool(adminKey, "demo_admin", map[string]any{"action": "wipe"}); !isErr || h.wipe.Load() != 1 {
		t.Fatalf("关闭开关后应恢复拦截: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}

	// 开关打开也不放宽作用域：write / read 仍不能执行 admin 级危险动作。
	h.setAgentConfig(map[string]any{"defenseMode": "observe", "allowDestructive": true})
	_, writeKey := h.createKey("writer", "write")
	if isErr, text := h.callTool(writeKey, "demo_admin", map[string]any{"action": "wipe"}); !isErr || h.wipe.Load() != 1 {
		t.Fatalf("write 不应越权执行危险动作: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	_, readKey := h.createKey("reader", "read")
	if isErr, text := h.callTool(readKey, "demo_admin", map[string]any{"action": "wipe"}); !isErr || h.wipe.Load() != 1 {
		t.Fatalf("read 不应调用处置类工具: isErr=%v text=%s wipe=%d", isErr, text, h.wipe.Load())
	}
	// 作用域同样约束新暴露的内置能力：read 不能写记忆/取消任务，write 可以既读又处置。
	if isErr, _ := h.callTool(readKey, "memory_save", map[string]any{"key": "k", "content": "v"}); !isErr {
		t.Fatal("read Key 不应写长期记忆")
	}
	if isErr, text := h.callTool(readKey, "memory_search", nil); isErr {
		t.Fatalf("read Key 应能读长期记忆: %s", text)
	}
	if isErr, text := h.callTool(writeKey, "cancel", nil); isErr || !strings.Contains(text, "后台任务") {
		t.Fatalf("write Key 应能调用处置类内置工具 cancel: isErr=%v text=%s", isErr, text)
	}

	var denied int64
	h.s.db.Model(&model.AuditLog{}).Where("action = ?", "mcp.tool.denied").Count(&denied)
	// admin 默认拦截 1 + 关闭开关后 1 + write 1 + read 1 + read 写记忆 1
	if denied != 5 {
		t.Fatalf("应记录 5 条 mcp.tool.denied，实际 %d", denied)
	}
}
