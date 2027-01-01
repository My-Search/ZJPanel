package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/mcp"
)

const wafMCPGroup = "waf"

var wafBuiltinRuleIDs = []int{
	910100, 910110, 910120, 910200, 910210, 910220, 910230, 910240,
	910250, 910260, 910270, 910280, 910290, 910300, 910310, 910320, 910330,
}

func wafMcpSchema(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}
func wafMcpStr(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func wafMcpInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func wafMcpBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func wafMcpObj(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc}
}
func wafMcpArr(desc, itemType string) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": itemType}}
}

func wafMcpMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func wafMcpStrSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })
	}
	return nil
}

func wafMcpBoolArg(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func wafMcpStrictDecode(v any, dst any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("参数 JSON 解析失败（请检查字段名与类型）: %w", err)
	}
	return nil
}

func wafMcpErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, edgewaf.ErrStale):
		return fmt.Errorf("%w: 策略版本已被其它操作更新，请重新读取后重试", edgewaf.ErrStale)
	case errors.Is(err, edgewaf.ErrOffline):
		return fmt.Errorf("%w: 实时防护判定进程离线或 Nginx 不可用，配置未发布", edgewaf.ErrOffline)
	case errors.Is(err, edgewaf.ErrInvalid):
		return fmt.Errorf("%w: 策略配置校验未通过，请检查字段取值与跨字段依赖", edgewaf.ErrInvalid)
	case errors.Is(err, edgewaf.ErrPackVersion):
		return fmt.Errorf("%w: 规则集版本不可变，同名同版本内容与已发布版本不同，请保存为新版本", edgewaf.ErrPackVersion)
	case errors.Is(err, edgewaf.ErrDeploy):
		return fmt.Errorf("%w: 配置下发 Nginx 失败，已保持原配置", edgewaf.ErrDeploy)
	}
	return err
}

func fetchEdgeRevisionConfig(m *edgewaf.Manager) (uint, edgewaf.Config, error) {
	v, err := m.View()
	return v.Revision, v.Config, err
}

func mutateEdgeConfig(fetch func() (uint, edgewaf.Config, error), publish func(uint, edgewaf.Config) (uint, error), mutate func(*edgewaf.Config) error) (uint, error) {
	for attempt := 0; attempt < 3; attempt++ {
		rev, cur, err := fetch()
		if err != nil {
			return 0, wafMcpErr(err)
		}
		next := edgewaf.CloneConfig(cur)
		if err := mutate(&next); err != nil {
			return 0, err
		}
		if err := next.Validate(); err != nil {
			return 0, wafMcpErr(edgewaf.ErrInvalid)
		}
		id, err := publish(rev, next)
		if errors.Is(err, edgewaf.ErrStale) {
			continue
		}
		if err != nil {
			return 0, wafMcpErr(err)
		}
		return id, nil
	}
	return 0, wafMcpErr(edgewaf.ErrStale)
}

func wafMcpTarget(args map[string]any) (edgewaf.ProfileTarget, error) {
	site := strings.TrimSpace(mcpStr(args, "site"))
	profile := strings.TrimSpace(mcpStr(args, "profile"))
	if site != "" && profile != "" {
		return edgewaf.ProfileTarget{}, errors.New("site 和 profile 只能二选一：site 表示网站作用域，profile 表示命名策略模板")
	}
	return edgewaf.ProfileTarget{Site: site, Profile: profile}, nil
}

func wafMcpRulePreset(p edgewaf.Profile, id int) string {
	if m, ok := p.RuleModes[id]; ok && (m == "block" || m == "observe" || m == "off") {
		return m
	}
	return edgewaf.DefaultRuleModeFor(id)
}

func wafMcpNormDisp(s string) string {
	if s == "" {
		return "off"
	}
	return s
}

func wafMcpProfileBrief(name string, p edgewaf.Profile) map[string]any {
	counts := map[string]int{"block": 0, "observe": 0, "off": 0}
	for _, id := range wafBuiltinRuleIDs {
		counts[wafMcpRulePreset(p, id)]++
	}
	return map[string]any{
		"name": name, "mode": p.Mode, "inspection": p.Inspection, "parseMode": p.ParseMode,
		"bodyLimitMode": wafMcpNormDisp(p.BodyLimitMode), "timeoutMode": wafMcpNormDisp(p.TimeoutMode),
		"bodyKB": p.BodyKB, "rate": p.Rate, "burst": p.Burst, "onLimit": p.OnLimit, "ruleCounts": counts,
	}
}

func (s *Server) edgeMCPManager() (*edgewaf.Manager, error) {
	if s.EdgeWAF == nil {
		return nil, errors.New("实时防护（EdgeWAF）未装配或不可用")
	}
	return s.EdgeWAF, nil
}

func (s *Server) registerWafMCPTools() {
	if s.MCPReg == nil {
		return
	}
	reg := func(name, desc string, schema map[string]any, mutating, destructive bool, fn func(args map[string]any) (any, error)) {
		t := &mcp.Tool{
			Name: name, Description: desc, InputSchema: schema, Owner: "core", Category: "waf",
			Mutating: mutating, Destructive: destructive,
			Group: wafMCPGroup, GroupLabel: "WAF 实时防护",
			GroupSummary: "全局默认与单网站防护策略、17 条内置检测规则动作、正文超限与超时处置、CC 限流、参数例外、访问规则、规则集与误报试算/事件核查",
		}
		t.Handler = func(args map[string]any) (string, error) {
			v, err := fn(args)
			if err != nil {
				return "", err
			}
			return mcpJSON(v)
		}
		_ = s.MCPReg.Register(t)
	}

	reg("waf_overview", "获取实时防护总览：当前 revision、全局默认策略、各策略模板摘要、每个网站的策略来源（跟随全局或单独配置）与生效模式、规则/例外/规则集数量和运行健康状态。排查或修改前先调用本工具确认现状。", wafMcpSchema(map[string]any{}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		c := v.Config
		domains := map[string]bool{}
		for _, s0 := range v.Sites {
			domains[strings.ToLower(s0.Domain)] = true
		}
		for d := range c.Sites {
			domains[d] = true
		}
		sites := []map[string]any{}
		for d := range domains {
			pname, p := edgewaf.EffectiveSiteProfile(c, d)
			custom := c.Sites[d] != "" && c.Sites[d] != c.Default
			sites = append(sites, map[string]any{
				"site": d, "custom": custom, "source": map[bool]string{true: "custom", false: "global"}[custom],
				"profile": pname, "mode": p.Mode,
			})
		}
		siteBriefs := []map[string]any{}
		for name, p := range c.Profiles {
			siteBriefs = append(siteBriefs, wafMcpProfileBrief(name, p))
		}
		return map[string]any{
			"revision": v.Revision, "defaultProfile": c.Default, "profiles": siteBriefs, "sites": sites,
			"routesCount": len(c.Routes), "rulesCount": len(c.Rules), "exceptionsCount": len(c.Exceptions),
			"packsCount": len(c.Packs), "groupsCount": len(c.Groups),
			"health": map[string]any{"configured": v.Health.Configured, "ready": v.Health.Ready, "active": v.Health.Active, "revision": v.Health.Revision, "workerOnline": v.Health.Worker.Online},
		}, nil
	})

	reg("waf_site_status", "查看某个网站的实时防护生效详情：是否单独配置、站点级生效 profile 完整内容，以及给定 path/method 时最终命中的请求级 profile（含路径策略覆盖）。", wafMcpSchema(map[string]any{
		"site":   wafMcpStr("网站域名（必填，如 api.example.com）"),
		"path":   wafMcpStr("可选，请求路径（如 /login），用于查看路径策略覆盖后的 profile"),
		"method": wafMcpStr("可选，HTTP 方法，默认 GET"),
	}, "site"), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		site := edgewaf.NormalizeSite(mcpStr(args, "site"))
		if !edgewaf.ValidSiteDomain(site) {
			return nil, errors.New("site 不是合法的小写域名")
		}
		c := v.Config
		pname, p := edgewaf.EffectiveSiteProfile(c, site)
		out := map[string]any{
			"site": site, "custom": c.Sites[site] != "" && c.Sites[site] != c.Default,
			"siteProfileName": pname, "profile": p, "defaultProfile": c.Default, "siteProfiles": c.Sites[site],
		}
		if path := mcpStr(args, "path"); path != "" {
			method := strings.ToUpper(strings.TrimSpace(mcpStr(args, "method")))
			if method == "" {
				method = "GET"
			}
			reqName, scope := c.ResolveRequest(site, path, method)
			reqP := c.Profiles[reqName]
			out["requestMatch"] = map[string]any{"method": method, "path": path, "profile": reqName, "routeScope": scope, "mode": reqP.Mode, "profileDetail": reqP}
		}
		return out, nil
	})

	reg("waf_policy_get", "读取实时防护完整配置快照与发布历史列表（revision/config/history）。也可传 revision 读取指定历史版本的完整配置。", wafMcpSchema(map[string]any{
		"revision": wafMcpInt("可选，历史版本号（不传返回当前生效配置）"),
	}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		if n := mcpInt(args, "revision"); n > 0 {
			cfg, err := m.Version(uint(n))
			if err != nil {
				return nil, wafMcpErr(err)
			}
			return map[string]any{"revision": n, "config": cfg}, nil
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		history := []map[string]any{}
		for _, r := range v.History {
			history = append(history, map[string]any{"id": r.ID, "createdAt": r.CreatedAt})
		}
		return map[string]any{"revision": v.Revision, "config": v.Config, "history": history}, nil
	})

	reg("waf_builtin_rules", "列出 17 条内置检测规则（编号、名称、是否扩展项、预设动作、在当前模式下是否生效为拦截/观察/关闭）。修改规则动作前先调用确认编号。扩展项受扩展内容检查档位限制，弱信号始终只观察。", wafMcpSchema(map[string]any{
		"site":    wafMcpStr("可选，查看某个网站视角的规则（会跟随其独立策略或全局）"),
		"profile": wafMcpStr("可选，查看某个命名策略模板的规则"),
	}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		target, err := wafMcpTarget(args)
		if err != nil {
			return nil, err
		}
		pname := v.Config.Default
		p := v.Config.Profiles[pname]
		if target.Site != "" {
			pname, p = edgewaf.EffectiveSiteProfile(v.Config, target.Site)
		} else if target.Profile != "" {
			var ok bool
			p, ok = v.Config.Profiles[target.Profile]
			if !ok {
				return nil, errors.New("指定 profile 不存在")
			}
			pname = target.Profile
		}
		rows := []map[string]any{}
		for _, id := range wafBuiltinRuleIDs {
			preset := wafMcpRulePreset(p, id)
			effective := preset
			note := ""
			if p.Mode == "off" || preset == "off" {
				effective = "off"
			} else if id >= 910250 && p.Inspection == "off" {
				effective = "inactive"
				note = "扩展内容检查关闭，规则不运行"
			} else if p.Mode == "observe" || preset == "observe" || (id >= 910250 && p.Inspection == "observe") {
				effective = "observe"
			} else {
				note = "强证据命中才拦截，弱信号仍只观察"
			}
			rows = append(rows, map[string]any{"id": id, "reason": edgeRuleReason(id), "extended": id >= 910250, "preset": preset, "effective": effective, "note": note})
		}
		return map[string]any{"profile": pname, "mode": p.Mode, "inspection": p.Inspection, "rules": rows}, nil
	})

	reg("waf_health", "检查实时防护判定进程在线状态、配置同步 revision 与各业务站点 Nginx 接入覆盖情况。", wafMcpSchema(map[string]any{}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		h, err := m.Health()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		cov, covErr := m.Coverage()
		out := map[string]any{"health": h}
		if covErr == nil {
			out["coverage"] = cov
		} else {
			out["coverageError"] = covErr.Error()
		}
		return out, nil
	})

	reg("waf_events", "查询实时防护命中/拦截事件（含误报标记状态），用于定位误报来源。返回精简字段，支持按站点、IP、路径、规则编号、结果过滤。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("可选，网站域名"), "ip": wafMcpStr("可选，来源 IP"), "path": wafMcpStr("可选，路径关键词"),
		"rule": wafMcpStr("可选，规则编号字符串如 910200"), "outcome": wafMcpStr("可选，结果过滤如 observe、requested、cancelled"),
		"requestId": wafMcpStr("可选，Request ID"), "review": wafMcpBool("可选，仅看已标误报的事件"),
		"days": wafMcpInt("可选，查询最近几天，默认 1"), "limit": wafMcpInt("可选，返回条数，默认 25，最大 100"),
	}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		days := mcpInt(args, "days")
		if days <= 0 {
			days = 1
		}
		limit := mcpInt(args, "limit")
		if limit <= 0 {
			limit = 25
		}
		if limit > 100 {
			limit = 100
		}
		f := edgewaf.EventFilter{Site: mcpStr(args, "site"), IP: mcpStr(args, "ip"), Path: mcpStr(args, "path"), Rule: mcpStr(args, "rule"), Outcome: mcpStr(args, "outcome"), RequestID: mcpStr(args, "requestId"), Review: wafMcpBoolArg(args["review"]), Days: days}
		events, err := m.SearchEvents(f)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		total, _ := m.CountEvents(f)
		rows := []map[string]any{}
		for i, ev := range events {
			if i >= limit {
				break
			}
			rows = append(rows, map[string]any{
				"id": ev.ID, "requestId": ev.RequestID, "time": ev.Time, "site": ev.Site, "ip": ev.IP,
				"method": ev.Method, "path": ev.Path, "rule": ev.Rule, "ruleIds": ev.RuleIDs, "reason": ev.Reason,
				"action": ev.Action, "outcome": ev.Outcome, "status": ev.Status, "param": ev.Param, "location": ev.Location, "review": ev.Review,
			})
		}
		return map[string]any{"total": total, "returned": len(rows), "events": rows}, nil
	})

	reg("waf_report", "获取实时防护汇总报表（检查数、命中数、拦截数、误报复核数、按原因分布）。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("可选，网站域名（不传为全部站点）"), "days": wafMcpInt("可选，统计天数，默认 1"),
	}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		days := mcpInt(args, "days")
		if days <= 0 {
			days = 1
		}
		r, err := m.Report(mcpStr(args, "site"), days)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		return r, nil
	})

	reg("waf_packs", "列出规则集库中所有规则集的名称、最新版本与全部历史版本号，以及当前策略已绑定使用的规则集引用。", wafMcpSchema(map[string]any{}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		packs, err := m.PackList()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		bound := []map[string]any{}
		for _, p := range v.Config.Packs {
			bound = append(bound, map[string]any{"name": p.Name, "version": p.Version, "disabled": p.Disabled, "ruleCount": len(p.Rules)})
		}
		return map[string]any{"available": packs, "bound": bound}, nil
	})

	reg("waf_pack_get", "读取指定规则集的规则内容与历史版本列表。version 省略或 0 时返回最新版本。", wafMcpSchema(map[string]any{
		"name": wafMcpStr("规则集名称（必填）"), "version": wafMcpInt("可选，版本号，0 表示最新"),
	}, "name"), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name := mcpStr(args, "name")
		versions, err := m.PackVersions(name)
		if err != nil || len(versions) == 0 {
			return nil, errors.New("规则集不存在: " + name)
		}
		ver := mcpInt(args, "version")
		if ver <= 0 {
			ver = versions[0]
		}
		pack, err := m.Pack(name, ver)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		return map[string]any{"versions": versions, "pack": pack}, nil
	})

	reg("waf_simulate", "单次请求试算（不修改任何配置、不写封禁或日志）：模拟某个请求在当前实时策略下会被放行、记录还是拦截，返回判定原因与命中的规则。可选 profilePatch 预览某组参数修改后这条请求的结果。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("网站域名（必填）"), "uri": wafMcpStr("请求 URI（必填，以 / 开头，可带查询串）"),
		"method": wafMcpStr("HTTP 方法，默认 GET"), "ip": wafMcpStr("来源 IP，默认 192.0.2.1"),
		"headers":      wafMcpObj("可选，请求头键值对（字符串值），如 {\"Content-Type\":\"application/json\"}"),
		"body":         wafMcpStr("可选，请求体字符串（最大 256 KiB）"),
		"profilePatch": wafMcpObj("可选，试算时临时套用的策略字段补丁（不落库），字段同 waf_profile_patch"),
	}, "site", "uri"), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		cfg := v.Config
		site := edgewaf.NormalizeSite(mcpStr(args, "site"))
		method := strings.ToUpper(strings.TrimSpace(mcpStr(args, "method")))
		if method == "" {
			method = "GET"
		}
		ip := mcpStr(args, "ip")
		if ip == "" {
			ip = "192.0.2.1"
		}
		if patch := wafMcpMap(args["profilePatch"]); len(patch) > 0 {
			t := edgewaf.ProfileTarget{Site: site}
			if _, err := edgewaf.PatchProfile(&cfg, t, patch); err != nil {
				return nil, err
			}
			if err := cfg.Validate(); err != nil {
				return nil, wafMcpErr(edgewaf.ErrInvalid)
			}
		}
		headers := map[string][]string{}
		for k, v0 := range wafMcpMap(args["headers"]) {
			switch x := v0.(type) {
			case string:
				headers[k] = []string{x}
			case []any:
				for _, it := range x {
					if s0, ok := it.(string); ok {
						headers[k] = append(headers[k], s0)
					}
				}
			}
		}
		if len(headers["Host"]) == 0 {
			headers["Host"] = []string{site}
		}
		ev, err := m.Simulate(edgewaf.Simulation{Config: cfg, Site: site, IP: ip, Method: method, URI: mcpStr(args, "uri"), Headers: headers, Body: mcpStr(args, "body")})
		if err != nil {
			return nil, wafMcpErr(err)
		}
		return ev, nil
	})

	reg("waf_preview_traffic", "流量预演：把当前实时策略（可选套用临时 profilePatch 到目标 site 或全局）跑在近期访问日志样本上，返回样本数、命中数和预估会拒绝数，不落库。用于开启拦截前评估误伤。", wafMcpSchema(map[string]any{
		"site":         wafMcpStr("可选，profilePatch 作用的网站域名（不传 patch 时忽略）"),
		"profilePatch": wafMcpObj("可选，预演时临时套用的策略字段补丁（不落库）"),
	}), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		if s.Logmap == nil {
			return nil, errors.New("访问日志采样（Logmap）未就绪，暂时无法做流量预演")
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		cfg := v.Config
		if patch := wafMcpMap(args["profilePatch"]); len(patch) > 0 {
			t := edgewaf.ProfileTarget{Site: strings.TrimSpace(mcpStr(args, "site"))}
			if _, err := edgewaf.PatchProfile(&cfg, t, patch); err != nil {
				return nil, err
			}
			if err := cfg.Validate(); err != nil {
				return nil, wafMcpErr(edgewaf.ErrInvalid)
			}
		}
		res, err := m.Preview(cfg, s.Logmap.SecuritySample())
		if err != nil {
			return nil, wafMcpErr(err)
		}
		return res, nil
	})

	reg("waf_replay", "批量重放自定义样本验证策略误报率/漏报率（不修改线上配置）。样本对象字段：site, method, uri, ip, headers, body, expect(allow/block)。", wafMcpSchema(map[string]any{
		"samples":      map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "请求样本数组（建议 <= 50 条，附 expect 字段可统计误拒绝 falsePositive）"},
		"profilePatch": wafMcpObj("可选，重放时临时套用的策略补丁"),
	}, "samples"), false, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		v, err := m.View()
		if err != nil {
			return nil, wafMcpErr(err)
		}
		cfg := v.Config
		if patch := wafMcpMap(args["profilePatch"]); len(patch) > 0 {
			if _, err := edgewaf.PatchProfile(&cfg, edgewaf.ProfileTarget{}, patch); err != nil {
				return nil, err
			}
		}
		in := edgewaf.ReplayInput{Config: cfg}
		if err := wafMcpStrictDecode(args["samples"], &in.Samples); err != nil {
			return nil, fmt.Errorf("samples 格式不正确: %w", err)
		}
		res, err := m.Replay(context.Background(), in)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		return res, nil
	})

	reg("waf_site_custom", "设置某个网站单独配置（custom=true，深拷贝当前生效策略生成独立 profile，后续修改只影响该网站）或恢复跟随全局（custom=false，清理不再被引用的独立副本）。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("网站域名（必填）"), "custom": wafMcpBool("true=单独配置；false=恢复跟随全局"),
	}, "site", "custom"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		site := mcpStr(args, "site")
		custom := wafMcpBoolArg(args["custom"])
		profileName := ""
		id, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			if custom {
				n, err := edgewaf.EnsureSiteCustomProfile(c, site)
				if err != nil {
					return err
				}
				profileName = n
				return nil
			}
			return edgewaf.SetSiteInherit(c, site)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": id, "site": edgewaf.NormalizeSite(site), "custom": custom, "profile": profileName}, nil
	})

	reg("waf_profile_patch", "局部修改策略参数（只改传入字段，其它保持原值，服务端原子读改写带版本保护）。作用目标三选一：传 site（网站域名，若未单独配置会自动创建独立副本，绝不影响全局）/ 传 profile（命名模板名）/ 都不传（改全局默认策略）。支持字段：mode(off/observe/block)、inspection、parseMode、bodyLimitMode、timeoutMode（后三者仅 block 才拒绝）、bodyKB、files、fileKB、extensions、mimeTypes、rate、burst、onLimit、adaptive、banSeconds、scopeRate、maxPerIP、maxConcurrent、budgetMS、riskThreshold、riskAction、botAction、botMinSignals 等 Bot 参数、userRate/userHeader/identityPeers、responseHeaders/responseKB/responseMIME、ruleModes（增量合并）。改 bodyLimitMode/timeoutMode 为 block 前建议先用 waf_preview_traffic 预演。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("可选，目标网站域名（与 profile 二选一）"), "profile": wafMcpStr("可选，目标命名策略模板名"),
		"patch": wafMcpObj("必填，要修改的字段键值对象，如 {\"mode\":\"block\",\"timeoutMode\":\"off\"}"),
	}, "patch"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		target, err := wafMcpTarget(args)
		if err != nil {
			return nil, err
		}
		patch := wafMcpMap(args["patch"])
		var changedName string
		id, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			n, err := edgewaf.PatchProfile(c, target, patch)
			changedName = n
			return err
		})
		if err != nil {
			return nil, err
		}
		p := mustProfile(m, changedName)
		return map[string]any{"ok": true, "revision": id, "profile": changedName, "summary": wafMcpProfileBrief(changedName, p)}, nil
	})

	reg("waf_rule_modes_set", "批量设置内置检测规则的动作（block=拦截、observe=观察记录、off=关闭不检测）。目标作用域规则同 waf_profile_patch（传 site 会自动为该网站建独立副本，不影响全局）。注意总模式为 block 时 block 动作才拦强证据；扩展规则还受 inspection 档位限制。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("可选，目标网站域名（与 profile 二选一）"), "profile": wafMcpStr("可选，目标命名策略模板名"),
		"modes": wafMcpObj("必填，规则编号字符串到动作的映射，如 {\"910200\":\"block\",\"910100\":\"observe\"}"),
	}, "modes"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		target, err := wafMcpTarget(args)
		if err != nil {
			return nil, err
		}
		raw := wafMcpMap(args["modes"])
		if len(raw) == 0 {
			return nil, errors.New("modes 不能为空")
		}
		modes := map[int]string{}
		for k, v := range raw {
			id, err := strconv.Atoi(strings.TrimSpace(k))
			if err != nil {
				return nil, fmt.Errorf("规则编号 %q 不是整数", k)
			}
			sMode, _ := v.(string)
			modes[id] = strings.ToLower(strings.TrimSpace(sMode))
		}
		changedName := ""
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			n, err := edgewaf.SetRuleModes(c, target, modes)
			changedName = n
			return err
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "profile": changedName, "summary": wafMcpProfileBrief(changedName, mustProfile(m, changedName))}, nil
	})

	reg("waf_profile_create", "新建命名策略模板（深拷贝现有模板或当前全局默认策略生成），可供路径策略引用或通过 waf_default_profile_set 设为全局默认。", wafMcpSchema(map[string]any{
		"name": wafMcpStr("新模板名（字母数字下划线中划线，1-48 位）"), "from": wafMcpStr("可选，源模板名，默认当前全局默认策略"),
		"setDefault": wafMcpBool("可选，是否同时设为全局默认，默认 false"),
	}, "name"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name, from := mcpStr(args, "name"), mcpStr(args, "from")
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.CreateProfile(c, name, from, wafMcpBoolArg(args["setDefault"]))
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "profile": name}, nil
	})

	reg("waf_profile_delete", "删除未被引用的命名策略模板。若仍被全局默认、某网站或路径策略引用会拒绝并列出引用位置。", wafMcpSchema(map[string]any{
		"name": wafMcpStr("要删除的策略模板名（必填）"),
	}, "name"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name := mcpStr(args, "name")
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.DeleteProfile(c, name)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "deleted": name}, nil
	})

	reg("waf_default_profile_set", "把某个已存在的策略模板设为全局默认策略（影响所有未单独配置网站，含改默认模板名指向）。", wafMcpSchema(map[string]any{
		"profile": wafMcpStr("已存在的策略模板名（必填）"),
	}, "profile"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name := mcpStr(args, "profile")
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.SetDefaultProfile(c, name)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "defaultProfile": name}, nil
	})

	reg("waf_exception_add", "新增或更新参数级例外（精确到网站+方法+路径+规则编号+参数名+位置，只放行该参数的指定规则，不误放整个 URL）。定位误报时优先用例外而不是全局关闭规则。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("网站域名（必填）"), "method": wafMcpStr("HTTP 方法，大写如 POST（必填）"),
		"path": wafMcpStr("精确请求路径（必填，以 / 开头，不带查询串）"), "rule": wafMcpInt("内置规则编号如 910200（必填）"),
		"arg": wafMcpStr("误报参数名（必填）"), "location": wafMcpStr("参数位置：query/form/json/xml/multipart/header/cookie/text（必填）"),
		"ttlMinutes": wafMcpInt("可选，有效分钟数，0 或省略表示长期有效"),
	}, "site", "method", "path", "rule", "arg", "location"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		ex := edgewaf.Exception{Site: mcpStr(args, "site"), Method: mcpStr(args, "method"), Path: mcpStr(args, "path"), Rule: mcpInt(args, "rule"), Arg: mcpStr(args, "arg"), Location: mcpStr(args, "location")}
		if ttl := mcpInt(args, "ttlMinutes"); ttl > 0 {
			ex.Expires = time.Now().Unix() + int64(ttl)*60
		}
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.UpsertException(c, ex)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "exception": ex}, nil
	})

	reg("waf_exception_remove", "删除参数级例外。传精确字段只删匹配项；可传部分字段批量清理（返回被删除的具体条目）。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("网站域名（强烈建议提供，避免误删其它站点例外）"), "method": wafMcpStr("可选，HTTP 方法"),
		"path": wafMcpStr("可选，精确路径"), "rule": wafMcpInt("可选，规则编号"), "arg": wafMcpStr("可选，参数名"), "location": wafMcpStr("可选，参数位置"),
	}), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		f := edgewaf.Exception{Site: mcpStr(args, "site"), Method: mcpStr(args, "method"), Path: mcpStr(args, "path"), Rule: mcpInt(args, "rule"), Arg: mcpStr(args, "arg"), Location: mcpStr(args, "location")}
		if f.Site == "" && f.Arg == "" && f.Path == "" && f.Rule == 0 {
			return nil, errors.New("至少提供一个过滤条件（建议提供 site）")
		}
		var removed int
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			removed = len(edgewaf.DeleteExceptions(c, f))
			return nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "removed": removed}, nil
	})

	reg("waf_access_rule_upsert", "新增或修改自定义访问规则。rule 对象字段：name(必填，同名则更新原规则)、action(默认 log 只记录；可选 log/allow/deny/challenge/captcha/limit/ban)、priority(默认 100 数字越小越先执行)、site、prefix、method、group、ipGroup、country(两位大写代码)、asn、hours、agent、client、severity、disabled、conditions([{location,name,pattern}]，最多 8 个 AND 条件)。建议先以 action=log 观察确认精确后再改 deny。", wafMcpSchema(map[string]any{
		"rule": wafMcpObj("规则对象（字段见说明）"), "index": wafMcpInt("可选，按规则数组下标更新（从 0 开始）；不传默认按 name 匹配或追加"),
	}, "rule"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		var r edgewaf.Rule
		if err := wafMcpStrictDecode(args["rule"], &r); err != nil {
			return nil, err
		}
		index := -1
		if v, ok := args["index"]; ok && v != nil {
			index = mcpInt(args, "index")
		}
		finalIdx := -1
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			var err error
			finalIdx, err = edgewaf.UpsertAccessRule(c, r, index)
			return err
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "index": finalIdx}, nil
	})

	reg("waf_access_rule_remove", "删除自定义访问规则（按 index 下标或 name 名称二选一，返回被删规则便于核对）。", wafMcpSchema(map[string]any{
		"index": wafMcpInt("可选，规则下标（从 0 开始）"), "name": wafMcpStr("可选，规则名称"),
	}), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		index := -1
		if v, ok := args["index"]; ok && v != nil {
			index = mcpInt(args, "index")
		}
		removed := []edgewaf.Rule{}
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			var err error
			removed, err = edgewaf.DeleteAccessRules(c, index, mcpStr(args, "name"))
			return err
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "removed": removed}, nil
	})

	reg("waf_ip_group_set", "创建或更新 IP 地址组（供访问规则或可信 IP 配置引用）。设置 remove=true 删除该组；若组仍被规则引用会拒绝删除。IP 支持单 IP 或 CIDR。", wafMcpSchema(map[string]any{
		"name": wafMcpStr("IP 组名（必填，字母数字下划线中划线）"), "ips": wafMcpArr("IP/CIDR 列表（至少 1 个）", "string"),
		"remove": wafMcpBool("可选，true 表示删除该组"),
	}, "name"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name := mcpStr(args, "name")
		ips := wafMcpStrSlice(args["ips"])
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.SetIPGroup(c, name, ips, wafMcpBoolArg(args["remove"]))
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "group": name}, nil
	})

	reg("waf_route_upsert", "新增或更新路径策略（按网站+方法+路径前缀匹配，引用已存在的命名策略模板 profile）。相同 site+method+prefix 会覆盖更新。最长前缀优先，同长度具体方法优先。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("网站域名（必填）"), "prefix": wafMcpStr("路径前缀（必填，以 / 开头，如 /admin）"),
		"method": wafMcpStr("可选，HTTP 方法如 POST（不传为所有方法）"), "profile": wafMcpStr("要引用的命名策略模板名（必填，需已存在）"),
	}, "site", "prefix", "profile"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		r := edgewaf.Route{Site: mcpStr(args, "site"), Prefix: mcpStr(args, "prefix"), Method: mcpStr(args, "method"), Profile: mcpStr(args, "profile")}
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.UpsertRoute(c, r)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "route": r}, nil
	})

	reg("waf_route_remove", "删除匹配 site + prefix + method 的路径策略（method 省略表示删除该方法为空的条目）。", wafMcpSchema(map[string]any{
		"site": wafMcpStr("网站域名（必填）"), "prefix": wafMcpStr("路径前缀（必填）"), "method": wafMcpStr("可选，HTTP 方法（精确匹配）"),
	}, "site", "prefix"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		removed := 0
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			removed = edgewaf.DeleteRoute(c, mcpStr(args, "site"), mcpStr(args, "prefix"), mcpStr(args, "method"))
			return nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "removed": removed}, nil
	})

	reg("waf_pack_publish", "把一组自定义规则保存为规则集的新版本（规则集版本不可变），并绑定到实时策略中发布生效。已绑定同名规则集时保留其 disabled 开关状态。", wafMcpSchema(map[string]any{
		"name":  wafMcpStr("规则集名称（必填，字母数字下划线中划线）"),
		"rules": wafMcpArr("规则对象数组（字段同访问规则 rule，name 在包内不可重复）", "object"),
	}, "name", "rules"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name := mcpStr(args, "name")
		var rules []edgewaf.Rule
		if err := wafMcpStrictDecode(args["rules"], &rules); err != nil {
			return nil, err
		}
		if len(rules) == 0 {
			return nil, errors.New("规则集 rules 不能为空")
		}
		saved, err := m.NewPackVersion(name, rules)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			return edgewaf.BindPack(c, saved)
		})
		if err != nil {
			return nil, errors.New("规则集已保存为 v" + strconv.Itoa(saved.Version) + "，但绑定发布未成功：" + err.Error())
		}
		return map[string]any{"ok": true, "revision": rev, "name": saved.Name, "version": saved.Version, "rulesCount": len(saved.Rules)}, nil
	})

	reg("waf_pack_unbind", "从当前实时策略中解除某个规则集的引用并发布（不删除规则集库里的历史版本记录）。", wafMcpSchema(map[string]any{
		"name": wafMcpStr("规则集名称（必填）"),
	}, "name"), true, false, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		name := mcpStr(args, "name")
		removed := false
		rev, err := mutateEdgeConfig(func() (uint, edgewaf.Config, error) { return fetchEdgeRevisionConfig(m) }, m.Publish, func(c *edgewaf.Config) error {
			var err error
			removed, err = edgewaf.UnbindPack(c, name)
			return err
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "revision": rev, "removed": removed}, nil
	})

	reg("waf_version_restore", "危险操作：把指定历史版本（revision）的完整配置作为新版本重新发布（历史记录保留）。执行前请先用 waf_policy_get 查看目标版本并与当前差异确认。", wafMcpSchema(map[string]any{
		"revision": wafMcpInt("要恢复的历史版本号（必填，>0，先用 waf_policy_get 查看 history）"),
	}, "revision"), true, true, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		targetID := mcpInt(args, "revision")
		if targetID <= 0 {
			return nil, errors.New("revision 必须大于 0")
		}
		target, err := m.Version(uint(targetID))
		if err != nil {
			return nil, wafMcpErr(err)
		}
		var newRev uint
		for attempt := 0; attempt < 3; attempt++ {
			curRev, _, err := fetchEdgeRevisionConfig(m)
			if err != nil {
				return nil, wafMcpErr(err)
			}
			newRev, err = m.Publish(curRev, edgewaf.CloneConfig(target))
			if errors.Is(err, edgewaf.ErrStale) {
				continue
			}
			if err != nil {
				return nil, wafMcpErr(err)
			}
			break
		}
		if newRev == 0 {
			return nil, wafMcpErr(edgewaf.ErrStale)
		}
		return map[string]any{"ok": true, "revision": newRev, "restoredFrom": targetID}, nil
	})

	reg("waf_policy_replace", "危险操作：用完整配置对象整体替换当前实时防护策略（必须带 expectedRevision 乐观锁，版本不一致立即拒绝，不会重试覆盖并发修改）。一般修改请优先用局部工具。", wafMcpSchema(map[string]any{
		"config":           wafMcpObj("完整策略配置对象（字段同 waf_policy_get 返回的 config）"),
		"expectedRevision": wafMcpInt("期望替换的当前 revision（必填，先调用 waf_policy_get 取得；版本不符直接报错）"),
	}, "config", "expectedRevision"), true, true, func(args map[string]any) (any, error) {
		m, err := s.edgeMCPManager()
		if err != nil {
			return nil, err
		}
		if _, ok := args["expectedRevision"]; !ok {
			return nil, errors.New("expectedRevision 必填")
		}
		expected := mcpInt(args, "expectedRevision")
		var cfg edgewaf.Config
		if err := wafMcpStrictDecode(args["config"], &cfg); err != nil {
			return nil, err
		}
		if err := cfg.Validate(); err != nil {
			return nil, wafMcpErr(edgewaf.ErrInvalid)
		}
		curRev, _, err := fetchEdgeRevisionConfig(m)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		if curRev != uint(expected) {
			return nil, wafMcpErr(edgewaf.ErrStale)
		}
		id, err := m.Publish(curRev, cfg)
		if err != nil {
			return nil, wafMcpErr(err)
		}
		return map[string]any{"ok": true, "revision": id, "previousRevision": curRev}, nil
	})
}

func mustProfile(m *edgewaf.Manager, name string) edgewaf.Profile {
	_, c, err := fetchEdgeRevisionConfig(m)
	if err != nil {
		return edgewaf.Profile{}
	}
	return c.Profiles[name]
}

func edgeRuleReason(id int) string { return builtinReasons[id] }

var builtinReasons = map[int]string{
	910100: "bad_method", 910110: "traversal", 910120: "sensitive_path", 910200: "sqli",
	910210: "xss", 910220: "rce", 910230: "lfi", 910240: "webshell", 910250: "rfi",
	910260: "ssrf", 910270: "xxe", 910280: "ssti", 910290: "nosql", 910300: "protocol",
	910310: "upload", 910320: "ldap", 910330: "xpath",
}
