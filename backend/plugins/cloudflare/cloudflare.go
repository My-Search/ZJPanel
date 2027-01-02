// Package cloudflare 内置插件：Cloudflare 域名与 Workers 管理。
//
// 在插件设置中配置 Cloudflare API Token（推荐）或 Global API Key 后：
//   - 管理域名：域名列表（多账号/搜索）+ DNS 记录增删改查（代理开关、TTL、MX/SRV/CAA 数据字段）
//   - 查看 Workers：账号下已部署的 Worker 脚本、绑定路由与 workers.dev 子域
//
// API 挂 /api/plugin/cloudflare/*（面板登录态），前端页 /plugin-assets/cloudflare/。
// 同时提供 MCP 工具（cloudflare_ 前缀），聚合到面板唯一 /mcp 端点。
package cloudflare

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

const (
	maxZonePages    = 30 // 域名列表分页上限（每页 50，最多 1500 个域名）
	zoneCacheTTL    = 30 * time.Second
	accountCacheTTL = time.Minute
)

// apiBase Cloudflare API 根地址（测试时替换为 httptest 服务器）。
var apiBase = "https://api.cloudflare.com/client/v4"

// officialMCPURL Cloudflare 官方 API MCP（Code Mode：search + execute 覆盖整个 Cloudflare API）。
const officialMCPURL = "https://mcp.cloudflare.com/mcp"

// Plugin Cloudflare 管理插件。凭证在 OnInit 时从声明式设置读取，
// 设置保存会触发插件重启，因此运行期凭证不会变化。
type Plugin struct {
	ctx sdk.Context

	token     string
	email     string
	globalKey string
	accountID string
	base      string // API 根地址（默认官方，可由设置覆盖）

	officialMCP      bool   // 是否继承 Cloudflare 官方 MCP
	officialMCPToken string // 官方 MCP 专用 Token（留空复用 token）
	officialMCPURL   string // 官方 MCP 端点（留空用官方地址）

	client *http.Client

	mu        sync.Mutex
	zoneCache map[string]zoneCache
	accCache  map[string]accountCache
}

type zoneCache struct {
	zones []map[string]any
	at    time.Time
}

type accountCache struct {
	accounts []accountInfo
	at       time.Time
}

type accountInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func New() sdk.Plugin {
	return &Plugin{
		client:    &http.Client{Timeout: 20 * time.Second},
		zoneCache: map[string]zoneCache{},
		accCache:  map[string]accountCache{},
	}
}

func (p *Plugin) Meta() sdk.Meta {
	return sdk.Meta{
		ID:              "cloudflare",
		Name:            "Cloudflare 管理",
		Version:         "0.2.0",
		Icon:            "cloud",
		Description:     "配置 Cloudflare API Token 后管理域名与 DNS 记录（增删改查、代理/TTL），并查看账号下已部署的 Workers 脚本与路由",
		MCPToolsSummary: "6 个精选工具（列域名 / 列 DNS 记录 / 新建 / 更新 / 删除 DNS 记录 / Workers）；开启「继承官方 MCP」后另含 search/execute（覆盖整个 Cloudflare API，需 API Token）。",
		Permissions:     []string{"http"},
		Menu:            []sdk.Menu{{Title: "Cloudflare", Icon: "cloud", Path: "/"}},
		Settings: []sdk.SettingDef{
			{Key: "api_token", Title: "Cloudflare API Token", Type: "password",
				Help: "推荐。在 https://dash.cloudflare.com/profile/api-tokens 创建；权限需包含 Zone.Zone Read、Zone.DNS Edit、Account.Workers Scripts Read（查看 Workers 需要）"},
			{Key: "email", Title: "账号邮箱（仅 Global API Key 方式）", Type: "text",
				Help: "仅使用 Global API Key 时填写（请求头 X-Auth-Email）；已填 API Token 时忽略"},
			{Key: "api_key", Title: "Global API Key（可选）", Type: "password",
				Help: "仅旧式 Global API Key 方式需要（X-Auth-Key）；已填 API Token 时优先使用 Token"},
			{Key: "account_id", Title: "Account ID（可选）", Type: "text",
				Help: "查看 Workers 使用的账号 ID；留空自动选择第一个可访问账号（多账号时建议填写）"},
			{Key: "api_base", Title: "API 端点（可选）", Type: "text",
				Help: "留空使用官方 https://api.cloudflare.com/client/v4；如经反代/加速访问可改为自己的地址"},
			{Key: "official_mcp", Title: "继承 Cloudflare 官方 MCP", Type: "switch", Default: "true",
				Help: "开启后自动连接官方 MCP（Streamable HTTP），把 search/execute 并入本插件的 MCP 组；需配置下方 Token 或上面的 API Token。关闭后只保留 6 个精选工具。"},
			{Key: "official_mcp_token", Title: "官方 MCP Token（可选）", Type: "password",
				Help: "留空复用上面的 Cloudflare API Token；官方 MCP 需要更宽权限（如 Account Resources: Read）时可单独填。开启 Client IP Address Filtering 的 Token 不受官方 MCP 支持。"},
			{Key: "official_mcp_url", Title: "官方 MCP 端点（可选）", Type: "text",
				Help: "留空使用 https://mcp.cloudflare.com/mcp；经反代/加速时可改为自己的 Streamable HTTP 端点。请勿使用 ?codemode=false（会注册数千个工具，面板会拒绝）。"},
		},
	}
}

func (p *Plugin) OnInit(ctx sdk.Context) error {
	p.ctx = ctx
	p.token, _ = ctx.SettingGet("api_token")
	p.email, _ = ctx.SettingGet("email")
	p.globalKey, _ = ctx.SettingGet("api_key")
	p.accountID, _ = ctx.SettingGet("account_id")
	p.base = apiBase
	if v, err := ctx.SettingGet("api_base"); err == nil && strings.TrimSpace(v) != "" {
		p.base = strings.TrimRight(strings.TrimSpace(v), "/")
	}
	// 官方 MCP 默认开启：设置不存在（老版本升级）或缺省为空时按开启处理，
	// 用户显式保存 "false" 才关闭。
	if v, err := ctx.SettingGet("official_mcp"); err == nil && strings.TrimSpace(v) != "" {
		p.officialMCP = !strings.EqualFold(strings.TrimSpace(v), "false")
	} else {
		p.officialMCP = true
	}
	p.officialMCPToken, _ = ctx.SettingGet("official_mcp_token")
	p.officialMCPURL, _ = ctx.SettingGet("official_mcp_url")

	// 路由：管理面全部挂 /api/plugin/cloudflare/*（面板登录态）。
	// 注意注册顺序：/zones/*/dns_records 系尾通配最后注册，先注册具体路径。
	ctx.RegisterRoute("GET", "/status", p.apiStatus)
	ctx.RegisterRoute("GET", "/accounts", p.apiAccounts)
	ctx.RegisterRoute("GET", "/zones", p.apiZones)
	ctx.RegisterRoute("GET", "/zones/*/dns_records", p.apiDnsList)
	ctx.RegisterRoute("POST", "/zones/*/dns_records", p.apiDnsSave)
	ctx.RegisterRoute("PUT", "/zones/*/dns_records/*", p.apiDnsUpdate)
	ctx.RegisterRoute("PATCH", "/zones/*/dns_records/*", p.apiDnsPatch)
	ctx.RegisterRoute("DELETE", "/zones/*/dns_records/*", p.apiDnsDelete)
	ctx.RegisterRoute("GET", "/workers", p.apiWorkers)

	registerMCP(ctx, p)

	// 继承 Cloudflare 官方 MCP：工具并入 plugin:cloudflare 组，token 只在内存中交给面板。
	if def, ok := p.inheritedMCPDef(); ok {
		if err := ctx.RegisterInheritedMCP(def); err != nil {
			p.ctx.Logf("声明继承官方 MCP 失败: %v", err)
		} else {
			p.ctx.Logf("已声明继承 Cloudflare 官方 MCP: %s", def.URL)
		}
	} else if p.officialMCP {
		p.ctx.Logf("已开启官方 MCP 继承，但未配置 API Token（official_mcp_token 或 api_token），跳过")
	}

	if !p.authed() {
		p.ctx.Logf("未配置 Cloudflare API 凭证，请在插件设置中填写 API Token")
	} else {
		p.ctx.Logf("初始化完成（授权方式: %s）", p.authMode())
	}
	return nil
}

func (p *Plugin) OnShutdown() {}

// ---- 授权 ----

func (p *Plugin) authed() bool {
	return p.token != "" || (p.email != "" && p.globalKey != "")
}

func (p *Plugin) authMode() string {
	switch {
	case p.token != "":
		return "API Token"
	case p.email != "" && p.globalKey != "":
		return "Global API Key"
	}
	return "未配置"
}

// authModeLabel 面向界面展示授权方式；未配置时按请求语言输出。
func (p *Plugin) authModeLabel(loc i18n.Locale) string {
	if !p.authed() {
		return i18n.T(loc, "plugin.cloudflare.auth.none", nil)
	}
	return p.authMode()
}

// inheritedMCPDef 返回当前设置下应继承的官方 MCP；关闭、无 Token 或 URL 非法时返回 false。
// Token 优先 official_mcp_token，留空复用插件现有 api_token。
func (p *Plugin) inheritedMCPDef() (sdk.InheritedMCP, bool) {
	if !p.officialMCP {
		return sdk.InheritedMCP{}, false
	}
	token := strings.TrimSpace(p.officialMCPToken)
	if token == "" {
		token = strings.TrimSpace(p.token)
	}
	if token == "" {
		return sdk.InheritedMCP{}, false
	}
	endpoint := strings.TrimSpace(p.officialMCPURL)
	if endpoint == "" {
		endpoint = officialMCPURL
	}
	return sdk.InheritedMCP{
		ID:         "official",
		Name:       "Cloudflare 官方 MCP",
		Transport:  "http",
		URL:        endpoint,
		AuthMode:   "bearer",
		Token:      token,
		TimeoutSec: 60,
		// 官方 MCP 的只读工具：Code Mode 的 search、文档/账号/只读查询类辅助工具；
		// execute 可执行任意 API 调用，默认按处置类处理。
		ReadOnlyTools: []string{
			"search",
			"docs",
			"whoami",
			"dns_records",
			"d1_studio",
			"workers_diagram",
		},
		// 防 ?codemode=false 把约 3000 个端点工具灌进注册表。
		MaxTools: 100,
	}, true
}

// ---- Cloudflare API 客户端 ----

type apiError struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Messages []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"messages"`
	Result     json.RawMessage `json:"result"`
	ResultInfo *resultInfo     `json:"result_info"`
}

type resultInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	Total      int `json:"total"`
	Count      int `json:"count"`
	TotalPages int `json:"total_pages"`
}

// cfError Cloudflare 返回的错误，携带 HTTP 状态码，便于 handler 选择响应码。
type cfError struct {
	status int
	hint   string
	msg    string
	code   string
	params map[string]any
}

func (e *cfError) Error() string { return e.msg }

// do 调用 Cloudflare API。body 为 nil 时 GET/DELETE，否则以 JSON 发送。
// 返回 result 原始 JSON 与分页信息；失败返回带状态码的 *cfError。
func (p *Plugin) do(method, path string, query url.Values, body any) (json.RawMessage, *resultInfo, error) {
	if !p.authed() {
		return nil, nil, &cfError{status: http.StatusBadRequest, code: "plugin.cloudflare.error.not_configured", msg: "未配置 Cloudflare API 凭证（请在插件设置中填写 API Token）"}
	}

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, &cfError{status: http.StatusInternalServerError, code: "plugin.cloudflare.error.request_body_failed", msg: "构造请求体失败: " + err.Error()}
		}
		rdr = bytes.NewReader(b)
	}
	base := p.base
	if base == "" {
		base = apiBase
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		return nil, nil, &cfError{status: http.StatusInternalServerError, code: "plugin.cloudflare.error.request_create_failed", msg: "构造请求失败: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	} else {
		req.Header.Set("X-Auth-Email", p.email)
		req.Header.Set("X-Auth-Key", p.globalKey)
	}
	if len(query) > 0 {
		req.URL.RawQuery = query.Encode()
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, nil, &cfError{status: http.StatusBadGateway, code: "plugin.cloudflare.error.request_failed", msg: "请求 Cloudflare 失败: " + err.Error()}
	}
	defer resp.Body.Close()
	bodyBuf, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, nil, &cfError{status: http.StatusBadGateway, code: "plugin.cloudflare.error.read_response_failed", msg: "读取 Cloudflare 响应失败: " + err.Error()}
	}

	var e apiError
	if err := json.Unmarshal(bodyBuf, &e); err != nil {
		return nil, nil, &cfError{
			status: resp.StatusCode,
			code:   "plugin.cloudflare.error.non_json_response",
			params: map[string]any{"status": resp.StatusCode},
			msg:    fmt.Sprintf("Cloudflare 返回非 JSON 响应（HTTP %d）", resp.StatusCode),
		}
	}
	if resp.StatusCode >= 400 || !e.Success {
		msgs := make([]string, 0, len(e.Errors)+len(e.Messages))
		for _, er := range e.Errors {
			msgs = append(msgs, fmt.Sprintf("[%d] %s", er.Code, er.Message))
		}
		for _, m := range e.Messages {
			msgs = append(msgs, fmt.Sprintf("[%d] %s", m.Code, m.Message))
		}
		msg := strings.Join(msgs, "；")
		if msg == "" {
			msg = fmt.Sprintf("Cloudflare 请求失败（HTTP %d）", resp.StatusCode)
		}
		return nil, nil, &cfError{
			status: resp.StatusCode,
			code:   "plugin.cloudflare.error.api_error",
			params: map[string]any{"status": resp.StatusCode},
			msg:    msg,
		}
	}
	return e.Result, e.ResultInfo, nil
}

// ---- 通用响应辅助 ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	loc := i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
	var ce *cfError
	if errors.As(err, &ce) {
		msg := ce.msg
		if ce.code != "" {
			msg = i18n.AppendDetail(loc, i18n.T(loc, ce.code, ce.params), ce.msg)
			if loc == i18n.ZH {
				msg = ce.msg
			}
		}
		if ce.hint != "" {
			msg += "（" + ce.hint + "）"
		}
		writeJSON(w, ce.status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": i18n.LocalizeDetail(loc, err)})
}

func ginH(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// pluginPath 派发层注入的剥离前缀后的子路径（handler 不能用 r.URL.Path，那是完整原始路径）。
func pluginPath(r *http.Request) string {
	if p := r.Header.Get("X-Plugin-Path"); p != "" {
		return p
	}
	return r.URL.Path
}

// pathSegments 把插件子路径拆成段，供 /zones/<id>/dns_records/<recordID> 这类路由取参。
func pathSegments(r *http.Request) []string {
	p := strings.Trim(pluginPath(r), "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// ---- 缓存 ----

func (p *Plugin) cachedZones(account string) ([]map[string]any, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.zoneCache[account]
	if !ok || time.Since(c.at) > zoneCacheTTL {
		return nil, false
	}
	return c.zones, true
}

func (p *Plugin) storeZones(account string, zones []map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.zoneCache[account] = zoneCache{zones: zones, at: time.Now()}
}

func (p *Plugin) cachedAccounts() ([]accountInfo, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.accCache[""]
	if !ok || time.Since(c.at) > accountCacheTTL {
		return nil, false
	}
	return c.accounts, true
}

func (p *Plugin) storeAccounts(accounts []accountInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accCache[""] = accountCache{accounts: accounts, at: time.Now()}
}

// fetchAccounts 拉取凭证可访问的账号列表（分页聚合）。
func (p *Plugin) fetchAccounts() ([]accountInfo, error) {
	if cached, ok := p.cachedAccounts(); ok {
		return cached, nil
	}
	var all []accountInfo
	for page := 1; page <= maxZonePages; page++ {
		q := url.Values{}
		q.Set("page", strconv.Itoa(page))
		q.Set("per_page", "50")
		raw, _, err := p.do("GET", "/accounts", q, nil)
		if err != nil {
			return nil, err
		}
		var list []accountInfo
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, i18n.Wrap(err, "plugin.cloudflare.error.parse_account_list", nil)
		}
		if len(list) == 0 {
			break
		}
		all = append(all, list...)
		if len(list) < 50 {
			break
		}
	}
	p.storeAccounts(all)
	return all, nil
}

// resolveAccount 取配置的 Account ID；未配置时取第一个可访问账号。
func (p *Plugin) resolveAccount() (string, error) {
	if p.accountID != "" {
		return p.accountID, nil
	}
	accs, err := p.fetchAccounts()
	if err != nil {
		return "", err
	}
	if len(accs) == 0 {
		return "", i18n.E("plugin.cloudflare.error.account_not_found", nil)
	}
	return accs[0].ID, nil
}
