package cloudflare

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"zjpanel/backend/internal/i18n"
)

// ---- 状态 / 账号 ----

func (p *Plugin) apiStatus(w http.ResponseWriter, r *http.Request) {
	loc := i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
	out := map[string]any{
		"authed":    p.authed(),
		"authMode":  p.authModeLabel(loc),
		"accountId": p.accountID,
	}
	if p.authed() {
		if accs, err := p.fetchAccounts(); err == nil {
			out["accounts"] = accs
			if p.accountID == "" && len(accs) > 0 {
				out["accountId"] = accs[0].ID
				out["accountName"] = accs[0].Name
			}
			for _, a := range accs {
				if a.ID == p.accountID {
					out["accountName"] = a.Name
				}
			}
		} else {
			out["error"] = i18n.LocalizeDetail(loc, err)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (p *Plugin) apiAccounts(w http.ResponseWriter, r *http.Request) {
	accs, err := p.fetchAccounts()
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if accs == nil {
		accs = []accountInfo{}
	}
	writeJSON(w, http.StatusOK, accs)
}

// ---- 域名（Zone） ----

// zoneView 前端展示用字段（裁剪 Cloudflare 原始结构，避免整包透传）。
type zoneView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	Paused      bool     `json:"paused"`
	Type        string   `json:"type"`
	AccountID   string   `json:"accountId"`
	AccountName string   `json:"accountName"`
	Plan        string   `json:"plan"`
	NameServers []string `json:"nameServers"`
	OriginalNS  []string `json:"originalNameServers"`
	CreatedOn   string   `json:"createdOn"`
	ModifiedOn  string   `json:"modifiedOn"`
	DevMode     int      `json:"developmentMode"`
	RecordCount int      `json:"recordCount,omitempty"`
}

type rawZone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	Paused      bool     `json:"paused"`
	Type        string   `json:"type"`
	DevMode     int      `json:"development_mode"`
	NameServers []string `json:"name_servers"`
	OriginalNS  []string `json:"original_name_servers"`
	CreatedOn   string   `json:"created_on"`
	ModifiedOn  string   `json:"modified_on"`
	Account     struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"account"`
	Plan struct {
		Name string `json:"name"`
	} `json:"plan"`
}

// fetchZones 拉全量域名并缓存（按账号分组；空 account 表示凭证可见的全部账号）。
func (p *Plugin) fetchZones(account string) ([]zoneView, error) {
	key := account
	if cached, ok := p.cachedZones(key); ok {
		return decodeZones(cached)
	}
	var raw []map[string]any
	for page := 1; page <= maxZonePages; page++ {
		q := url.Values{}
		q.Set("page", strconv.Itoa(page))
		q.Set("per_page", "50")
		q.Set("order", "name")
		q.Set("direction", "asc")
		if account != "" {
			q.Set("account.id", account)
		}
		res, info, err := p.do("GET", "/zones", q, nil)
		if err != nil {
			return nil, err
		}
		var list []map[string]any
		if err := json.Unmarshal(res, &list); err != nil {
			return nil, i18n.Wrap(err, "plugin.cloudflare.error.parse_zone_list", nil)
		}
		raw = append(raw, list...)
		if info != nil && info.TotalPages > 0 && page >= info.TotalPages {
			break
		}
		if len(list) < 50 {
			break
		}
	}
	p.storeZones(key, raw)
	return decodeZones(raw)
}

func decodeZones(raw []map[string]any) ([]zoneView, error) {
	out := make([]zoneView, 0, len(raw))
	for _, item := range raw {
		b, err := json.Marshal(item)
		if err != nil {
			continue
		}
		var z rawZone
		if err := json.Unmarshal(b, &z); err != nil {
			continue
		}
		out = append(out, zoneView{
			ID: z.ID, Name: z.Name, Status: z.Status, Paused: z.Paused, Type: z.Type,
			AccountID: z.Account.ID, AccountName: z.Account.Name, Plan: z.Plan.Name,
			NameServers: z.NameServers, OriginalNS: z.OriginalNS,
			CreatedOn: z.CreatedOn, ModifiedOn: z.ModifiedOn, DevMode: z.DevMode,
		})
	}
	return out, nil
}

// apiZones 域名列表：?search= 模糊匹配域名，?account= 过滤账号。
// 前端一次拿全量（缓存 30s），搜索/切换账号在前端完成，避免每次输入都打 Cloudflare。
func (p *Plugin) apiZones(w http.ResponseWriter, r *http.Request) {
	account := strings.TrimSpace(r.URL.Query().Get("account"))
	search := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("search")))
	zones, err := p.fetchZones(account)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if search != "" {
		filtered := zones[:0]
		for _, z := range zones {
			if strings.Contains(strings.ToLower(z.Name), search) || strings.Contains(strings.ToLower(z.AccountName), search) {
				filtered = append(filtered, z)
			}
		}
		zones = filtered
	}
	if zones == nil {
		zones = []zoneView{}
	}
	writeJSON(w, http.StatusOK, ginH("zones", zones, "total", len(zones)))
}

// ---- DNS 记录 ----

// dnsRecordView 前端/ MCP 共用结构；data 原样透传（SRV/CAA/LOC 等结构化内容）。
type dnsRecordView struct {
	ID         string         `json:"id"`
	ZoneID     string         `json:"zoneId"`
	ZoneName   string         `json:"zoneName"`
	Type       string         `json:"type"`
	Name       string         `json:"name"`
	Content    string         `json:"content"`
	TTL        int            `json:"ttl"`
	Proxied    bool           `json:"proxied"`
	Proxiable  bool           `json:"proxiable"`
	Priority   *int           `json:"priority,omitempty"`
	Comment    string         `json:"comment,omitempty"`
	Tags       []string       `json:"tags,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
	CreatedOn  string         `json:"createdOn"`
	ModifiedOn string         `json:"modifiedOn"`
}

type rawDNSRecord struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Name       string         `json:"name"`
	Content    string         `json:"content"`
	TTL        int            `json:"ttl"`
	Proxied    bool           `json:"proxied"`
	Proxiable  bool           `json:"proxiable"`
	Priority   *int           `json:"priority"`
	Comment    string         `json:"comment"`
	Tags       []string       `json:"tags"`
	Data       map[string]any `json:"data"`
	CreatedOn  string         `json:"created_on"`
	ModifiedOn string         `json:"modified_on"`
}

func toRecordView(zoneID, zoneName string, raw json.RawMessage) (dnsRecordView, error) {
	var rr rawDNSRecord
	if err := json.Unmarshal(raw, &rr); err != nil {
		return dnsRecordView{}, err
	}
	return dnsRecordView{
		ID: rr.ID, ZoneID: zoneID, ZoneName: zoneName, Type: rr.Type, Name: rr.Name,
		Content: rr.Content, TTL: rr.TTL, Proxied: rr.Proxied, Proxiable: rr.Proxiable,
		Priority: rr.Priority, Comment: rr.Comment, Tags: rr.Tags, Data: rr.Data,
		CreatedOn: rr.CreatedOn, ModifiedOn: rr.ModifiedOn,
	}, nil
}

// zoneFromPath 从 /zones/<id>/dns_records[/<recordID>] 取 zoneID 与 recordID。
func zoneFromPath(r *http.Request) (zoneID, recordID string) {
	segs := pathSegments(r) // zones / <zoneID> / dns_records / [recordID]
	if len(segs) >= 2 && segs[0] == "zones" {
		zoneID = segs[1]
	}
	if len(segs) >= 4 && segs[2] == "dns_records" {
		recordID = segs[3]
	}
	return
}

// zoneName 把 zoneID 映射成域名（记录名补全/展示用）。
// 先查缓存；未命中时按 zoneID 直接查一次接口，避免冷启动时拿不到域名
// 导致相对记录名（如 www）无法补全成 FQDN。查询失败返回空串，不阻断主流程。
func (p *Plugin) zoneName(zoneID string) string {
	if zoneID == "" {
		return ""
	}
	if cached, ok := p.cachedZones(""); ok {
		if zs, err := decodeZones(cached); err == nil {
			for _, z := range zs {
				if z.ID == zoneID {
					return z.Name
				}
			}
		}
	}
	res, _, err := p.do("GET", "/zones/"+url.PathEscape(zoneID), nil, nil)
	if err != nil {
		return ""
	}
	var z rawZone
	if json.Unmarshal(res, &z) != nil {
		return ""
	}
	return z.Name
}

// apiDnsList 记录列表：?type=&search=&page=&perPage=（search 交给 Cloudflare 的 search 参数）。
func (p *Plugin) apiDnsList(w http.ResponseWriter, r *http.Request) {
	zoneID, _ := zoneFromPath(r)
	if zoneID == "" {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.zone_id_required", nil)
		return
	}
	q := r.URL.Query()
	params := url.Values{}
	page := atoiDefault(q.Get("page"), 1)
	perPage := atoiDefault(q.Get("perPage"), 100)
	if perPage < 1 || perPage > 500 {
		perPage = 100
	}
	params.Set("page", strconv.Itoa(page))
	params.Set("per_page", strconv.Itoa(perPage))
	params.Set("order", "type")
	params.Set("direction", "asc")
	if t := strings.TrimSpace(q.Get("type")); t != "" && t != "ALL" {
		params.Set("type", t)
	}
	if s := strings.TrimSpace(q.Get("search")); s != "" {
		params.Set("search", s)
	}

	res, info, err := p.do("GET", "/zones/"+url.PathEscape(zoneID)+"/dns_records", params, nil)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(res, &raws); err != nil {
		writeErrMsg(w, r, http.StatusBadGateway, "plugin.cloudflare.error.parse_dns_records", nil)
		return
	}
	zname := p.zoneName(zoneID)
	records := make([]dnsRecordView, 0, len(raws))
	for _, raw := range raws {
		if rv, err := toRecordView(zoneID, zname, raw); err == nil {
			records = append(records, rv)
		}
	}
	out := ginH("records", records, "page", page, "perPage", perPage)
	if info != nil {
		out["total"] = info.Total
		out["totalPages"] = info.TotalPages
	}
	writeJSON(w, http.StatusOK, out)
}

// dnsPayload 创建/更新请求体。指针字段用于区分「未提供」与「显式置零/置空」：
// 更新时只发送请求里出现的字段（Cloudflare 的 PUT 是全量、PATCH 是局部，这里统一按出现字段处理）。
type dnsPayload struct {
	Type     *string        `json:"type"`
	Name     *string        `json:"name"`
	Content  *string        `json:"content"`
	TTL      *int           `json:"ttl"`
	Proxied  *bool          `json:"proxied"`
	Priority *int           `json:"priority"`
	Comment  *string        `json:"comment"`
	Tags     *[]string      `json:"tags"`
	Data     map[string]any `json:"data"`
}

func (d dnsPayload) body() map[string]any {
	out := map[string]any{}
	if d.Type != nil {
		out["type"] = *d.Type
	}
	if d.Name != nil {
		out["name"] = *d.Name
	}
	if d.Content != nil {
		out["content"] = *d.Content
	}
	if d.TTL != nil {
		out["ttl"] = *d.TTL
	}
	if d.Proxied != nil {
		out["proxied"] = *d.Proxied
	}
	if d.Priority != nil {
		out["priority"] = *d.Priority
	}
	if d.Comment != nil {
		out["comment"] = *d.Comment
	}
	if d.Tags != nil {
		out["tags"] = *d.Tags
	}
	if d.Data != nil {
		out["data"] = d.Data
	}
	return out
}

// normalizeBody 统一写请求体：类型大写、相对记录名补全为 FQDN（与 MCP 工具行为一致）。
func normalizeBody(body map[string]any, d dnsPayload, zoneName string) {
	if d.Type != nil {
		body["type"] = strings.ToUpper(strings.TrimSpace(*d.Type))
	}
	if d.Name != nil {
		body["name"] = normalizeRecordName(*d.Name, zoneName)
	}
}

// validateDNS 基本校验：新建必须给 type/name/content；内容不能为空串。
func validateDNS(d dnsPayload, create bool) error {
	if create {
		if d.Type == nil || strings.TrimSpace(*d.Type) == "" {
			return i18n.E("plugin.cloudflare.error.record_type_required", nil)
		}
		if d.Name == nil || strings.TrimSpace(*d.Name) == "" {
			return i18n.E("plugin.cloudflare.error.record_name_required", nil)
		}
		if d.Content == nil || strings.TrimSpace(*d.Content) == "" {
			return i18n.E("plugin.cloudflare.error.record_content_required", nil)
		}
	}
	if d.Type != nil {
		t := strings.ToUpper(strings.TrimSpace(*d.Type))
		valid := map[string]bool{
			"A": true, "AAAA": true, "CAA": true, "CERT": true, "CNAME": true, "DNSKEY": true,
			"DS": true, "HTTPS": true, "LOC": true, "MX": true, "NAPTR": true, "NS": true,
			"OPENPGPKEY": true, "PTR": true, "SMIMEA": true, "SRV": true, "SVCB": true,
			"SSHFP": true, "TLSA": true, "TXT": true, "URI": true,
		}
		if !valid[t] {
			return i18n.E("plugin.cloudflare.error.invalid_record_type", map[string]any{"type": t})
		}
	}
	if d.TTL != nil && *d.TTL != 1 && (*d.TTL < 60 || *d.TTL > 86400) {
		return i18n.E("plugin.cloudflare.error.invalid_ttl", nil)
	}
	if d.Proxied != nil && *d.Proxied && d.Type != nil {
		t := strings.ToUpper(strings.TrimSpace(*d.Type))
		if t != "A" && t != "AAAA" && t != "CNAME" {
			return i18n.E("plugin.cloudflare.error.proxied_type_unsupported", map[string]any{"type": t})
		}
	}
	return nil
}

// apiDnsSave 新建记录。
func (p *Plugin) apiDnsSave(w http.ResponseWriter, r *http.Request) {
	zoneID, _ := zoneFromPath(r)
	if zoneID == "" {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.zone_id_required", nil)
		return
	}
	var d dnsPayload
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.request_body_parse", nil)
		return
	}
	if err := validateDNS(d, true); err != nil {
		writeErrStatus(w, r, http.StatusBadRequest, err)
		return
	}
	body := d.body()
	normalizeBody(body, d, p.zoneName(zoneID))
	res, _, err := p.do("POST", "/zones/"+url.PathEscape(zoneID)+"/dns_records", nil, body)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	rv, _ := toRecordView(zoneID, p.zoneName(zoneID), res)
	p.ctx.Logf("已创建 DNS 记录 %s %s → %s", rv.Type, rv.Name, rv.Content)
	writeJSON(w, http.StatusOK, ginH("ok", true, "record", rv))
}

// apiDnsUpdate 更新记录。PATCH 局部更新，PUT 也按「只发出现的字段」处理（对前端更宽容）。
func (p *Plugin) apiDnsUpdate(w http.ResponseWriter, r *http.Request) {
	zoneID, recordID := zoneFromPath(r)
	if zoneID == "" || recordID == "" {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.missing_record_id", nil)
		return
	}
	var d dnsPayload
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.request_body_parse", nil)
		return
	}
	if err := validateDNS(d, false); err != nil {
		writeErrStatus(w, r, http.StatusBadRequest, err)
		return
	}
	body := d.body()
	if len(body) == 0 {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.empty_update", nil)
		return
	}
	normalizeBody(body, d, p.zoneName(zoneID))
	method := http.MethodPatch
	if r.Method == http.MethodPut {
		method = http.MethodPut
	}
	res, _, err := p.do(method, "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, body)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	rv, _ := toRecordView(zoneID, p.zoneName(zoneID), res)
	p.ctx.Logf("已更新 DNS 记录 %s %s → %s", rv.Type, rv.Name, rv.Content)
	writeJSON(w, http.StatusOK, ginH("ok", true, "record", rv))
}

// apiDnsPatch 前端「切换代理 / 改 TTL」等快捷操作走这里（与 apiDnsUpdate 同实现，语义更明确）。
func (p *Plugin) apiDnsPatch(w http.ResponseWriter, r *http.Request) { p.apiDnsUpdate(w, r) }

// apiDnsDelete 删除记录。
func (p *Plugin) apiDnsDelete(w http.ResponseWriter, r *http.Request) {
	zoneID, recordID := zoneFromPath(r)
	if zoneID == "" || recordID == "" {
		writeErrMsg(w, r, http.StatusBadRequest, "plugin.cloudflare.error.missing_record_id", nil)
		return
	}
	if _, _, err := p.do("DELETE", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, nil); err != nil {
		writeErr(w, r, err)
		return
	}
	p.ctx.Logf("已删除 DNS 记录 zone=%s record=%s", zoneID, recordID)
	writeJSON(w, http.StatusOK, ginH("ok", true))
}

// ---- Workers ----

type workerRoute struct {
	ZoneID   string `json:"zoneId"`
	ZoneName string `json:"zoneName"`
	ID       string `json:"id"`
	Pattern  string `json:"pattern"`
	Script   string `json:"script"`
}

type workerScript struct {
	ID                string        `json:"id"`
	CreatedOn         string        `json:"createdOn"`
	ModifiedOn        string        `json:"modifiedOn"`
	CompatibilityDate string        `json:"compatibilityDate,omitempty"`
	UsageModel        string        `json:"usageModel,omitempty"`
	HasModules        bool          `json:"hasModules"`
	Routes            []workerRoute `json:"routes"`
	DevURL            string        `json:"devUrl,omitempty"`
}

// apiWorkers 账号下的 Worker 脚本 + 路由 + workers.dev 子域。
// 路由是 zone 维度的，需按账号内各域名逐个查询；并发上限 8，单域名失败不影响整体结果。
func (p *Plugin) apiWorkers(w http.ResponseWriter, r *http.Request) {
	account := strings.TrimSpace(r.URL.Query().Get("account"))
	if account == "" {
		var err error
		if account, err = p.resolveAccount(); err != nil {
			writeErr(w, r, err)
			return
		}
	}

	res, _, err := p.do("GET", "/accounts/"+url.PathEscape(account)+"/workers/scripts", nil, nil)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var raws []struct {
		ID                string `json:"id"`
		CreatedOn         string `json:"created_on"`
		ModifiedOn        string `json:"modified_on"`
		CompatibilityDate string `json:"compatibility_date"`
		UsageModel        string `json:"usage_model"`
		HasModules        bool   `json:"has_modules"`
	}
	if err := json.Unmarshal(res, &raws); err != nil {
		writeErrMsg(w, r, http.StatusBadGateway, "plugin.cloudflare.error.parse_worker_list", nil)
		return
	}
	scripts := make([]workerScript, 0, len(raws))
	byName := map[string]int{}
	for _, s := range raws {
		byName[s.ID] = len(scripts)
		scripts = append(scripts, workerScript{
			ID: s.ID, CreatedOn: s.CreatedOn, ModifiedOn: s.ModifiedOn,
			CompatibilityDate: s.CompatibilityDate, UsageModel: s.UsageModel,
			HasModules: s.HasModules, Routes: []workerRoute{},
		})
	}

	subdomain := ""
	if res, _, err := p.do("GET", "/accounts/"+url.PathEscape(account)+"/workers/subdomain", nil, nil); err == nil {
		var sd struct {
			Subdomain string `json:"subdomain"`
		}
		if json.Unmarshal(res, &sd) == nil {
			subdomain = sd.Subdomain
		}
	}
	if subdomain != "" {
		for i := range scripts {
			scripts[i].DevURL = scripts[i].ID + "." + subdomain + ".workers.dev"
		}
	}

	// 路由聚合：账号内域名逐个查 /zones/<id>/workers/routes。
	zones, zerr := p.fetchZones(account)
	routes := []workerRoute{}
	routeErrors := []string{}
	if zerr != nil {
		routeErrors = append(routeErrors, i18n.T(i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language")), "plugin.cloudflare.error.fetch_zones", nil)+": "+zerr.Error())
	} else {
		const workers = 8
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, z := range zones {
			z := z
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				res, _, err := p.do("GET", "/zones/"+url.PathEscape(z.ID)+"/workers/routes", nil, nil)
				if err != nil {
					mu.Lock()
					routeErrors = append(routeErrors, z.Name+": "+err.Error())
					mu.Unlock()
					return
				}
				var list []struct {
					ID      string `json:"id"`
					Pattern string `json:"pattern"`
					Script  string `json:"script"`
				}
				if json.Unmarshal(res, &list) != nil {
					return
				}
				mu.Lock()
				for _, rt := range list {
					routes = append(routes, workerRoute{ZoneID: z.ID, ZoneName: z.Name, ID: rt.ID, Pattern: rt.Pattern, Script: rt.Script})
				}
				mu.Unlock()
			}()
		}
		wg.Wait()
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].ZoneName != routes[j].ZoneName {
			return routes[i].ZoneName < routes[j].ZoneName
		}
		return routes[i].Pattern < routes[j].Pattern
	})
	for _, rt := range routes {
		if idx, ok := byName[rt.Script]; ok {
			scripts[idx].Routes = append(scripts[idx].Routes, rt)
		}
	}
	sort.Slice(scripts, func(i, j int) bool { return scripts[i].ID < scripts[j].ID })

	out := ginH("accountId", account, "subdomain", subdomain, "scripts", scripts,
		"routes", routes, "zoneCount", len(zones))
	if len(routeErrors) > 0 {
		out["warnings"] = routeErrors
	}
	writeJSON(w, http.StatusOK, out)
}

func atoiDefault(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// writeErrMsg 返回只有语义码的本地化错误（不附带技术细节）。
func writeErrMsg(w http.ResponseWriter, r *http.Request, status int, code string, params map[string]any) {
	loc := i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
	writeJSON(w, status, map[string]string{"error": i18n.T(loc, code, params)})
}

// writeErrStatus 返回指定状态码的可本地化错误；cfError 的类型与状态码仍优先。
func writeErrStatus(w http.ResponseWriter, r *http.Request, status int, err error) {
	var ce *cfError
	if errors.As(err, &ce) {
		writeErr(w, r, err)
		return
	}
	loc := i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
	writeJSON(w, status, map[string]string{"error": i18n.LocalizeDetail(loc, err)})
}
