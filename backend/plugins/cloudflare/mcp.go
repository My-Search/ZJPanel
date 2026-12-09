package cloudflare

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

// registerMCP 声明 Cloudflare 域的 MCP 工具（聚合到面板唯一 /mcp，名称自动加 cloudflare_ 前缀）。
// 只读工具显式 Mutating=false；写操作标注 Mutating，供 AI 运维智能体的观察/确认模式过滤。
// 注意：SDK 的 MCPToolOptions 目前只透传 Mutating/Category/Actions，
// 删除类工具的 Destructive 仅作语义标注（防御分级按 Mutating 处理）。
func registerMCP(ctx sdk.Context, p *Plugin) {
	ctx.RegisterMCPToolWithOptions("list_zones", "列出 Cloudflare 账号下可管理的域名（含状态/套餐/账号）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"search": map[string]any{"type": "string", "description": "域名关键字过滤（可选）"},
			},
		},
		sdk.MCPToolOptions{Category: "cloudflare", Mutating: false},
		func(args map[string]any) (string, error) {
			search := strings.ToLower(str(args["search"]))
			zones, err := p.fetchZones("")
			if err != nil {
				return "", err
			}
			out := make([]map[string]any, 0, len(zones))
			for _, z := range zones {
				if search != "" && !strings.Contains(strings.ToLower(z.Name), search) {
					continue
				}
				out = append(out, map[string]any{
					"id": z.ID, "name": z.Name, "status": z.Status, "paused": z.Paused,
					"plan": z.Plan, "accountId": z.AccountID, "accountName": z.AccountName,
				})
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		})

	ctx.RegisterMCPToolWithOptions("list_dns_records", "列出指定域名的 DNS 记录（zone 传域名或 zoneId）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"zone": map[string]any{"type": "string", "description": "域名（如 example.com）或 zoneId"},
				"type": map[string]any{"type": "string", "description": "记录类型过滤，如 A / CNAME / TXT（可选）"},
				"name": map[string]any{"type": "string", "description": "记录名包含关键字（可选）"},
			},
			"required": []string{"zone"},
		},
		sdk.MCPToolOptions{Category: "cloudflare", Mutating: false},
		func(args map[string]any) (string, error) {
			zoneID, err := p.resolveZoneID(str(args["zone"]))
			if err != nil {
				return "", err
			}
			params := url.Values{}
			params.Set("per_page", "500")
			if t := strings.ToUpper(strings.TrimSpace(str(args["type"]))); t != "" {
				params.Set("type", t)
			}
			if s := strings.TrimSpace(str(args["name"])); s != "" {
				params.Set("search", s)
			}
			res, info, err := p.do("GET", "/zones/"+url.PathEscape(zoneID)+"/dns_records", params, nil)
			if err != nil {
				return "", err
			}
			var raws []json.RawMessage
			if err := json.Unmarshal(res, &raws); err != nil {
				return "", i18n.Wrap(err, "plugin.cloudflare.error.parse_dns_records", nil)
			}
			zname := p.zoneName(zoneID)
			out := make([]map[string]any, 0, len(raws))
			for _, raw := range raws {
				rv, err := toRecordView(zoneID, zname, raw)
				if err != nil {
					continue
				}
				m := map[string]any{
					"id": rv.ID, "type": rv.Type, "name": rv.Name, "content": rv.Content,
					"ttl": rv.TTL, "proxied": rv.Proxied, "proxiable": rv.Proxiable,
				}
				if rv.Priority != nil {
					m["priority"] = *rv.Priority
				}
				if rv.Comment != "" {
					m["comment"] = rv.Comment
				}
				if len(rv.Data) > 0 {
					m["data"] = rv.Data
				}
				out = append(out, m)
			}
			summary := map[string]any{"zone": zname, "zoneId": zoneID, "records": out}
			if info != nil {
				summary["total"] = info.Total
			}
			b, _ := json.Marshal(summary)
			return string(b), nil
		})

	ctx.RegisterMCPToolWithOptions("create_dns_record", "在指定域名下创建 DNS 记录",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"zone":     map[string]any{"type": "string", "description": "域名或 zoneId"},
				"type":     map[string]any{"type": "string", "description": "记录类型：A/AAAA/CNAME/TXT/MX/NS/SRV/CAA 等"},
				"name":     map[string]any{"type": "string", "description": "记录名，如 www 或完整 FQDN；根域名用 @"},
				"content":  map[string]any{"type": "string", "description": "记录内容（IP / 目标域名 / 文本）"},
				"ttl":      map[string]any{"type": "integer", "description": "TTL 秒，1 表示自动（可选，默认 1）"},
				"proxied":  map[string]any{"type": "boolean", "description": "是否开启 Cloudflare 代理（仅 A/AAAA/CNAME，可选）"},
				"priority": map[string]any{"type": "integer", "description": "优先级（MX/SRV 需要）"},
				"comment":  map[string]any{"type": "string", "description": "备注（可选）"},
			},
			"required": []string{"zone", "type", "name", "content"},
		},
		sdk.MCPToolOptions{Category: "cloudflare", Mutating: true},
		func(args map[string]any) (string, error) {
			zoneID, err := p.resolveZoneID(str(args["zone"]))
			if err != nil {
				return "", err
			}
			d := payloadFromArgs(args)
			if err := validateDNS(d, true); err != nil {
				return "", err
			}
			body := d.body()
			body["type"] = strings.ToUpper(strings.TrimSpace(*d.Type))
			body["name"] = normalizeRecordName(*d.Name, p.zoneName(zoneID))
			res, _, err := p.do("POST", "/zones/"+url.PathEscape(zoneID)+"/dns_records", nil, body)
			if err != nil {
				return "", err
			}
			rv, _ := toRecordView(zoneID, p.zoneName(zoneID), res)
			p.ctx.Logf("MCP 创建 DNS 记录 %s %s → %s", rv.Type, rv.Name, rv.Content)
			b, _ := json.Marshal(rv)
			return string(b), nil
		})

	ctx.RegisterMCPToolWithOptions("update_dns_record", "更新 DNS 记录（只传需要修改的字段）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"zone":     map[string]any{"type": "string", "description": "域名或 zoneId"},
				"recordId": map[string]any{"type": "string", "description": "DNS 记录 ID"},
				"type":     map[string]any{"type": "string", "description": "新类型（可选）"},
				"name":     map[string]any{"type": "string", "description": "新记录名（可选）"},
				"content":  map[string]any{"type": "string", "description": "新内容（可选）"},
				"ttl":      map[string]any{"type": "integer", "description": "新 TTL（可选）"},
				"proxied":  map[string]any{"type": "boolean", "description": "代理开关（可选）"},
				"priority": map[string]any{"type": "integer", "description": "优先级（可选）"},
				"comment":  map[string]any{"type": "string", "description": "备注（可选）"},
			},
			"required": []string{"zone", "recordId"},
		},
		sdk.MCPToolOptions{Category: "cloudflare", Mutating: true},
		func(args map[string]any) (string, error) {
			zoneID, err := p.resolveZoneID(str(args["zone"]))
			if err != nil {
				return "", err
			}
			recordID := strings.TrimSpace(str(args["recordId"]))
			if recordID == "" {
				return "", i18n.E("plugin.cloudflare.error.record_id_required", nil)
			}
			d := payloadFromArgs(args)
			if err := validateDNS(d, false); err != nil {
				return "", err
			}
			body := d.body()
			if len(body) == 0 {
				return "", i18n.E("plugin.cloudflare.error.empty_update", nil)
			}
			if d.Type != nil {
				body["type"] = strings.ToUpper(strings.TrimSpace(*d.Type))
			}
			if d.Name != nil {
				body["name"] = normalizeRecordName(*d.Name, p.zoneName(zoneID))
			}
			res, _, err := p.do("PATCH", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, body)
			if err != nil {
				return "", err
			}
			rv, _ := toRecordView(zoneID, p.zoneName(zoneID), res)
			p.ctx.Logf("MCP 更新 DNS 记录 %s %s → %s", rv.Type, rv.Name, rv.Content)
			b, _ := json.Marshal(rv)
			return string(b), nil
		})

	ctx.RegisterMCPToolWithOptions("delete_dns_record", "删除 DNS 记录（危险操作，需 API Key 具备 admin 作用域）",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"zone":     map[string]any{"type": "string", "description": "域名或 zoneId"},
				"recordId": map[string]any{"type": "string", "description": "DNS 记录 ID"},
			},
			"required": []string{"zone", "recordId"},
		},
		sdk.MCPToolOptions{Category: "cloudflare", Mutating: true},
		func(args map[string]any) (string, error) {
			zoneID, err := p.resolveZoneID(str(args["zone"]))
			if err != nil {
				return "", err
			}
			recordID := strings.TrimSpace(str(args["recordId"]))
			if recordID == "" {
				return "", i18n.E("plugin.cloudflare.error.record_id_required", nil)
			}
			if _, _, err := p.do("DELETE", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, nil); err != nil {
				return "", err
			}
			p.ctx.Logf("MCP 删除 DNS 记录 zone=%s record=%s", zoneID, recordID)
			b, _ := json.Marshal(map[string]any{"ok": true, "zoneId": zoneID, "recordId": recordID})
			return string(b), nil
		})

	ctx.RegisterMCPToolWithOptions("list_workers", "列出账号下已部署的 Cloudflare Workers 脚本、绑定路由与 workers.dev 子域",
		map[string]any{"type": "object", "properties": map[string]any{}},
		sdk.MCPToolOptions{Category: "cloudflare", Mutating: false},
		func(args map[string]any) (string, error) {
			account, err := p.resolveAccount()
			if err != nil {
				return "", err
			}
			res, _, err := p.do("GET", "/accounts/"+url.PathEscape(account)+"/workers/scripts", nil, nil)
			if err != nil {
				return "", err
			}
			var raws []struct {
				ID         string `json:"id"`
				ModifiedOn string `json:"modified_on"`
				UsageModel string `json:"usage_model"`
			}
			if err := json.Unmarshal(res, &raws); err != nil {
				return "", i18n.Wrap(err, "plugin.cloudflare.error.parse_worker_list", nil)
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
			scripts := make([]map[string]any, 0, len(raws))
			for _, s := range raws {
				m := map[string]any{"name": s.ID, "modifiedOn": s.ModifiedOn, "usageModel": s.UsageModel, "routes": []any{}}
				if subdomain != "" {
					m["devUrl"] = s.ID + "." + subdomain + ".workers.dev"
				}
				scripts = append(scripts, m)
			}
			// 路由按域名逐个查（zone 维度），失败只记警告
			warnings := []string{}
			if zones, err := p.fetchZones(account); err == nil {
				index := map[string]map[string]any{}
				for _, m := range scripts {
					index[m["name"].(string)] = m
				}
				for _, z := range zones {
					res, _, err := p.do("GET", "/zones/"+url.PathEscape(z.ID)+"/workers/routes", nil, nil)
					if err != nil {
						warnings = append(warnings, z.Name+": "+err.Error())
						continue
					}
					var list []struct {
						ID      string `json:"id"`
						Pattern string `json:"pattern"`
						Script  string `json:"script"`
					}
					if json.Unmarshal(res, &list) != nil {
						continue
					}
					for _, rt := range list {
						if m, ok := index[rt.Script]; ok {
							rs := m["routes"].([]any)
							m["routes"] = append(rs, map[string]any{"zone": z.Name, "pattern": rt.Pattern, "id": rt.ID})
						}
					}
				}
			}
			out := map[string]any{"accountId": account, "subdomain": subdomain, "scripts": scripts}
			if len(warnings) > 0 {
				out["warnings"] = warnings
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		})
}

// resolveZoneID 支持传域名或 zoneId；传域名时从缓存/接口中匹配。
func (p *Plugin) resolveZoneID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", i18n.E("plugin.cloudflare.error.zone_id_required", nil)
	}
	zones, err := p.fetchZones("")
	if err != nil {
		return "", err
	}
	for _, z := range zones {
		if z.ID == s {
			return z.ID, nil
		}
	}
	for _, z := range zones {
		if strings.EqualFold(z.Name, s) {
			return z.ID, nil
		}
	}
	return "", i18n.E("plugin.cloudflare.error.zone_not_found", map[string]any{"zone": s})
}

// payloadFromArgs 把 MCP 参数转成 dnsPayload（未提供的字段保持 nil，不参与更新）。
func payloadFromArgs(args map[string]any) dnsPayload {
	var d dnsPayload
	if v := strings.TrimSpace(str(args["type"])); v != "" {
		d.Type = &v
	}
	if v := strings.TrimSpace(str(args["name"])); v != "" {
		d.Name = &v
	}
	if v := strings.TrimSpace(str(args["content"])); v != "" {
		d.Content = &v
	}
	if v, ok := args["ttl"]; ok && v != nil {
		n := int(num(v))
		d.TTL = &n
	}
	if v, ok := args["proxied"].(bool); ok {
		d.Proxied = &v
	}
	if v, ok := args["priority"]; ok && v != nil {
		n := int(num(v))
		d.Priority = &n
	}
	if v := str(args["comment"]); v != "" {
		d.Comment = &v
	}
	return d
}

// normalizeRecordName 允许传 "@" 或相对名（www）或完整 FQDN，统一成 Cloudflare 接受的完整名。
func normalizeRecordName(name, zoneName string) string {
	name = strings.TrimSpace(name)
	if zoneName == "" {
		return name
	}
	if name == "@" || name == "" {
		return zoneName
	}
	if strings.EqualFold(name, zoneName) || strings.HasSuffix(strings.ToLower(name), "."+strings.ToLower(zoneName)) {
		return name
	}
	return name + "." + zoneName
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// num 兼容 JSON 数字解析出的 float64 与字符串数字。
func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f
	}
	return 0
}
