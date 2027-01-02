package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

const hostDefenseMCPGroup = "host_defense"

func hdMcpScopeHost(args map[string]any) (uint, error) {
	id := mcpUint(args, "hostId")
	if id == 0 {
		return 0, errors.New("hostId 必填且必须大于 0")
	}
	return id, nil
}

func hdMcpPolicyScope(args map[string]any) (string, error) {
	scope := strings.TrimSpace(mcpStr(args, "scope"))
	if scope == "" {
		if mcpUint(args, "hostId") == 0 {
			scope = "global"
		} else {
			scope = "host"
		}
	}
	switch scope {
	case "global", "group", "host":
	default:
		return "", errors.New("scope 必须是 global、group 或 host")
	}
	if scope != "global" && mcpUint(args, "hostId") == 0 {
		return "", errors.New("scope 为 host 或 group 时必须提供 hostId（group 用该分组内任意一台主机的 hostId 定位分组）")
	}
	return scope, nil
}

func hdMcpPolicyVersion(args map[string]any) (uint, error) {
	raw, ok := args["version"]
	if !ok || raw == nil {
		return 0, errors.New("version 必填（先用 host_defense_policy_get 读取当前 Version，用于乐观锁防并发覆盖）")
	}
	return mcpUint(args, "version"), nil
}

func hdMcpCompactEvent(ev model.DefenseEvent) map[string]any {
	return map[string]any{
		"id": ev.ID, "hostId": ev.HostID, "time": ev.Time, "kind": ev.Kind, "category": ev.Category,
		"severity": ev.Severity, "state": ev.State, "count": ev.Count, "ip": ev.IP, "user": ev.User,
		"country": ev.Country, "method": ev.Method, "path": ev.Path, "process": ev.Process, "action": ev.Action,
	}
}

func (s *Server) registerHostDefenseMCPTools() {
	if s.MCPReg == nil {
		return
	}
	reg := func(name, desc string, schema map[string]any, mutating, destructive bool, fn func(args map[string]any) (any, error)) {
		t := &mcp.Tool{
			Name: name, Description: desc, InputSchema: schema, Owner: "core", Category: "host_defense",
			Mutating: mutating, Destructive: destructive,
			Group: hostDefenseMCPGroup, GroupLabel: "主机防御",
			GroupSummary: "主机主动防御策略（全局/分组/主机作用域与版本保护）、基线审计、安全事件复核、权限修复与文件隔离恢复、封禁解封、登录会话",
			Handler: func(args map[string]any) (string, error) {
				v, err := fn(args)
				if err != nil {
					return "", err
				}
				return mcpJSON(v)
			},
		}
		_ = s.MCPReg.Register(t)
	}

	reg("host_defense_status", "读取某台主机的防御运行状态与策略核验结果：health（Agent 上报哈希/持久化/日志监控/扫描进度）、策略同步核验状态 policyState（verified/mismatch/notPersisted/unverified）、期望策略版本与 hash、正在执行的审计任务、各严重级别待处理事件数。注意下发返回的 pushed 数不等于已生效，必须核对本工具的 policyState。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		h := s.Agent.DefenseReport(id)
		var counts []map[string]any
		if s.db != nil {
			var rows []struct {
				Severity string
				Total    int
			}
			_ = s.db.Model(&model.DefenseEvent{}).Select("severity, count(*) AS total").Where("host_id = ? AND state IN ?", id, []string{"open", "verify", "auto", "investigating"}).Group("severity").Scan(&rows).Error
			for _, r := range rows {
				counts = append(counts, map[string]any{"severity": r.Severity, "total": r.Total})
			}
		}
		out := map[string]any{"hostId": id, "health": h, "task": s.Agent.AuditProgress(id), "pending": counts}
		if view, err := s.Agent.DefensePolicy(id, "host", false); err == nil {
			state := "unverified"
			if h.Hash != "" && h.Status != "stale" && h.Status != "offline" && h.Status != "unknown" {
				if !h.Persisted || h.Error != "" {
					state = "notPersisted"
				} else if h.Hash == view.Hash && h.Revision == view.Effective.Revision {
					state = "verified"
				} else {
					state = "mismatch"
				}
			}
			out["policyState"] = state
			out["desired"] = map[string]any{"hash": view.Hash, "revision": view.Effective.Revision, "source": view.Source, "loginAudit": view.Effective.LoginAudit}
		}
		return out, nil
	})

	reg("host_defense_policy_get", "读取主机主动防御策略（支持 global 全局 / group 分组 / host 单机作用域），返回生效策略 effective、本作用域草稿 template、继承状态 inherit、乐观锁版本号 version（修改前必须读取）、策略来源 source 和可选历史版本。scope=group 时必须给该分组内一台主机的 hostId。", wafMcpSchema(map[string]any{
		"scope":   wafMcpStr("作用域：global / group / host；默认有 hostId 时取 host，否则 global"),
		"hostId":  wafMcpInt("主机 ID：scope 为 host/group 时必填，global 时可选（传入可同时拿全局历史）"),
		"history": wafMcpBool("可选，是否包含历史版本列表，默认 false"),
	}), false, false, func(args map[string]any) (any, error) {
		scope, err := hdMcpPolicyScope(args)
		if err != nil {
			return nil, err
		}
		history := wafMcpBoolArg(args["history"])
		id := mcpUint(args, "hostId")
		if id > 0 {
			v, err := s.Agent.DefensePolicy(id, scope, history)
			if err != nil {
				return nil, err
			}
			return v, nil
		}
		pol := s.Agent.GetDefensePolicy()
		v := agent.PolicyView{Scope: "global", Source: "global", Effective: pol, Template: pol}
		if s.db != nil {
			var rows []model.DefenseRevision
			if err := s.db.Where("scope = ?", agent.GlobalDefense).Order("id desc").Limit(50).Find(&rows).Error; err == nil {
				if len(rows) > 0 {
					v.Version = rows[0].ID
				}
				if history {
					for _, r := range rows {
						var hp agent.HostDefensePolicy
						_ = json.Unmarshal([]byte(r.Policy), &hp)
						v.History = append(v.History, agent.PolicyVersion{DefenseRevision: r, Value: hp})
					}
				}
			}
		}
		return v, nil
	})

	reg("host_defense_checks", "读取主机 8 类基线审计（ssh、accounts、persistence、exposure、webshell、system、docker、software）最近一次结果摘要（状态、覆盖度、高危/告警数量），以及当前后台审计任务进度。需要完整发现项列表再用 host_defense_audit_run。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		latest := s.Agent.LatestChecks(id)
		summaries := []map[string]any{}
		for _, kind := range agent.AuditKinds {
			c, ok := latest[kind]
			if !ok {
				summaries = append(summaries, map[string]any{"kind": kind, "state": "unrun"})
				continue
			}
			row := map[string]any{"kind": kind, "checkedAt": c.CheckedAt, "ok": c.OK, "error": c.Error, "state": "unknown"}
			if b, err := json.Marshal(c.Result); err == nil && len(b) > 0 {
				var r agentproto.AuditResult
				if json.Unmarshal(b, &r) == nil && (r.Findings != nil || r.Coverage != nil) {
					crit, warn := 0, 0
					for _, f := range r.Findings {
						if f.Risk == "critical" {
							crit++
						} else if f.Risk == "warn" {
							warn++
						}
					}
					row["state"] = r.State
					row["coverage"] = r.Coverage
					row["critical"] = crit
					row["warn"] = warn
					row["findings"] = len(r.Findings)
					row["fixable"] = func() int {
						n := 0
						for _, f := range r.Findings {
							if f.Fix != "" {
								n++
							}
						}
						return n
					}()
				}
			}
			summaries = append(summaries, row)
		}
		return map[string]any{"hostId": id, "task": s.Agent.AuditProgress(id), "checks": summaries}, nil
	})

	reg("host_defense_audit_start", "在主机上启动一次异步只读基线审计（不修改主机配置，后台执行；传 kind=all 依次跑全部 8 类）。返回启动成功后用 host_defense_audit_status / host_defense_checks 轮询进度与结果。主机需在线且支持 defense_v2。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
		"kind":   wafMcpStr("审计类型：ssh / accounts / persistence / exposure / webshell / system / docker / software / all，默认 ssh"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		kind := strings.TrimSpace(mcpStr(args, "kind"))
		if kind == "" {
			kind = "ssh"
		}
		if err := s.Agent.StartDefenseAudit(id, kind); err != nil {
			return nil, fmt.Errorf("启动审计失败（可能主机离线、Agent 不支持 defense_v2 或已有审计在跑）: %w", err)
		}
		return map[string]any{"ok": true, "hostId": id, "kind": kind, "status": "started"}, nil
	})

	reg("host_defense_audit_history", "列出某台主机指定类型（或不指定类型时全部类型）的历史审计运行记录（不含完整 findings 内容，供挑选 runId 查看详情）。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "kind": wafMcpStr("可选，审计类型如 webshell"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		if s.db == nil {
			return nil, errors.New("数据库未就绪")
		}
		q := s.db.Where("host_id = ?", id)
		if kind := mcpStr(args, "kind"); kind != "" {
			q = q.Where("kind = ?", kind)
		}
		rows := []model.DefenseCheck{}
		if err := q.Order("id desc").Limit(100).Find(&rows).Error; err != nil {
			return nil, err
		}
		return map[string]any{"runs": rows}, nil
	})

	reg("host_defense_audit_run", "读取一次指定审计运行（runId）的完整结果 findings 明细（规则名已按当前语言本地化）。每项包含在数组中的下标位置、id、risk、value、fix（permissions/quarantine/空）。执行修复/隔离时的 index 与 checkedAt 必须取自这一次运行的结果，不能混用历史 run 与最新 run。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "runId": wafMcpInt("审计运行记录 ID（来自 host_defense_audit_history 或最新检查记录，必填）"),
	}, "hostId", "runId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		runID := mcpUint(args, "runId")
		if runID == 0 {
			return nil, errors.New("runId 必填且必须大于 0")
		}
		if s.db == nil {
			return nil, errors.New("数据库未就绪")
		}
		var row model.DefenseCheck
		if err := s.db.Where("host_id = ? AND id = ?", id, runID).First(&row).Error; err != nil {
			return nil, fmt.Errorf("审计记录不存在: %w", err)
		}
		var res agentproto.AuditResult
		if row.Result != "" {
			if err := json.Unmarshal([]byte(row.Result), &res); err != nil {
				return nil, err
			}
		}
		res = localizedAudit(i18n.LastSeen(), res)
		items := res.Findings
		outFindings := make([]map[string]any, 0, len(items))
		for i, f := range items {
			outFindings = append(outFindings, map[string]any{
				"index": i, "id": f.ID, "name": f.Name, "risk": f.Risk, "value": f.Value, "advice": f.Advice,
				"source": f.Source, "expected": f.Expected, "fix": f.Fix,
			})
		}
		return map[string]any{
			"id": row.ID, "hostId": row.HostID, "kind": row.Kind, "state": row.State, "checkedAt": row.CreatedAt,
			"error": row.Error, "coverage": res.Coverage, "findings": outFindings,
		}, nil
	})

	reg("host_defense_events", "查询主机主动防御安全事件（SSH 爆破、可疑进程、文件篡改、WebShell、封禁记录等）。hostId 省略或为 0 时跨全部主机查询。支持状态（含 pending 表示未结事件 open/investigating/auto/verify）、严重级别、分类、关键词、RFC3339 时间范围与分页过滤。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("可选，主机 ID；0 或省略表示全部主机"), "state": wafMcpStr("可选，状态或 pending（open/investigating/verify/auto/resolved/ignored/false_positive）"),
		"severity": wafMcpStr("可选，级别如 critical / warn / info"), "category": wafMcpStr("可选，事件分类或 ban（只看封禁类）"), "kind": wafMcpStr("可选，具体事件类型"),
		"q": wafMcpStr("可选，关键词（匹配 IP、用户、路径、进程名）"), "from": wafMcpStr("可选，开始时间 RFC3339"), "to": wafMcpStr("可选，结束时间 RFC3339"),
		"page": wafMcpInt("可选，页码默认 1"), "limit": wafMcpInt("可选，每页条数默认 20，最大 100"),
	}), false, false, func(args map[string]any) (any, error) {
		f := agent.DefenseFilter{
			Category: mcpStr(args, "category"), Kind: mcpStr(args, "kind"), State: mcpStr(args, "state"),
			Severity: mcpStr(args, "severity"), Q: mcpStr(args, "q"), Page: mcpInt(args, "page"), Limit: mcpInt(args, "limit"),
		}
		if v := mcpStr(args, "from"); v != "" {
			tm, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, errors.New("from 必须是 RFC3339 时间格式")
			}
			f.From = tm
		}
		if v := mcpStr(args, "to"); v != "" {
			tm, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, errors.New("to 必须是 RFC3339 时间格式")
			}
			f.To = tm
		}
		page, err := s.Agent.DefenseEvents(mcpUint(args, "hostId"), f)
		if err != nil {
			return nil, err
		}
		items := make([]map[string]any, 0, len(page.Items))
		for _, ev := range page.Items {
			items = append(items, hdMcpCompactEvent(ev))
		}
		return map[string]any{"total": page.Total, "returned": len(items), "items": items}, nil
	})

	reg("host_defense_event_detail", "查看单条安全事件的详情、处置复核历史、关联事件与同期 Web 命中记录。related 最多返回最近 30 条。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("事件所属主机 ID（必填）"), "eventId": wafMcpInt("事件 ID（必填）"),
	}, "hostId", "eventId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		eid := mcpUint(args, "eventId")
		if eid == 0 {
			return nil, errors.New("eventId 必填且必须大于 0")
		}
		d, err := s.Agent.DefenseDetail(id, eid)
		if err != nil {
			return nil, err
		}
		related := make([]map[string]any, 0, len(d.Related))
		for i, ev := range d.Related {
			if i >= 30 {
				break
			}
			related = append(related, hdMcpCompactEvent(ev))
		}
		web := d.Web
		if len(web) > 20 {
			web = web[:20]
		}
		return map[string]any{"event": d.Event, "history": d.History, "related": related, "web": web, "hosts": d.Hosts, "first": d.First, "last": d.Last}, nil
	})

	reg("host_defense_event_review", "复核/流转一条安全事件状态（不删除原始证据，只追加一条复核历史记录）。state 可选：investigating（调查中）、verify（待核验）、resolved（已解决）、ignored（忽略）、false_positive（误报）、open（重新打开）。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "eventId": wafMcpInt("事件 ID（必填）"),
		"state": wafMcpStr("新状态（必填）：investigating / verify / resolved / ignored / false_positive / open"),
		"note":  wafMcpStr("可选，复核备注（最长 2048 字）"),
	}, "hostId", "eventId", "state"), true, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		eid := mcpUint(args, "eventId")
		state := mcpStr(args, "state")
		if err := s.Agent.ReviewDefense(id, eid, state, mcpStr(args, "note")); err != nil {
			return nil, fmt.Errorf("复核失败（请检查 state 是否合法、事件是否存在）: %w", err)
		}
		return map[string]any{"ok": true, "hostId": id, "eventId": eid, "state": state}, nil
	})

	reg("host_defense_sessions", "读取主机当前活跃 SSH 登录会话以及面板通过 SSH/终端连到该主机的会话列表（排查异常登录用）。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		list, err := s.Agent.LoginSessions(id)
		if err != nil {
			return nil, fmt.Errorf("读取登录会话失败（主机可能离线或 Agent 不支持）: %w", err)
		}
		panel := []map[string]any{}
		if s.Term != nil {
			for _, term := range s.Term.List() {
				if term["hostId"] == id {
					panel = append(panel, map[string]any{"kind": term["kind"], "createdAt": term["createdAt"], "clients": term["clients"]})
				}
			}
		}
		return map[string]any{"sessions": list, "panel": panel}, nil
	})

	reg("host_defense_ban_status", "读取主机防火墙封禁现状：封禁后端、托管状态、当前生效的临时封禁 IP 与过期时间、漂移或冲突标记。执行封禁/解封后可用它核对实际效果。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		st, err := s.Agent.FirewallState(id)
		if err != nil {
			return nil, err
		}
		if st == nil {
			return map[string]any{"status": "unknown"}, nil
		}
		return st.Agent, nil
	})

	reg("host_defense_recovery_list", "列出主机上可供回滚恢复的处置快照（权限修复前备份、文件隔离记录等），供 host_defense_remediate(action=restore) 恢复使用。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		v, err := s.Agent.DefenseAction(id, agent.Remediation{Action: "list"})
		if err != nil {
			return nil, err
		}
		return v, nil
	})

	reg("host_defense_honeypot_status", "读取主机蜜罐运行状态与配置：本机与远程 Linux 主机均可直接使用。返回 status（state 运行状态、sshAddr/httpAddr 监听地址、activeConns/activeSessions 活跃连接与会话、logins/commands/httpHits/bans 捕获计数、sshErr/httpErr 监听错误）、policy（enabled/sshPort/httpDecoy/httpPort/autoBan/banThreshold/banWindowSecs/banSeconds/maxPerIp，autoBan 默认 false 仅观察记录）与 recentEvents（近期蜜罐事件，不含完整证据）。开启或修改蜜罐请用 host_defense_policy_save，在 policy 中传 honeypot 对象；关闭蜜罐传 enabled=false。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), false, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		out := s.Agent.HoneypotOverview(id)
		page, err := s.Agent.DefenseEvents(id, agent.DefenseFilter{Category: "honeypot", Page: 1, Limit: 5})
		if err == nil {
			items := make([]map[string]any, 0, len(page.Items))
			for _, ev := range page.Items {
				items = append(items, hdMcpCompactEvent(ev))
			}
			out["recentEvents"] = items
		}
		return out, nil
	})

	reg("host_defense_policy_save", "保存并下发主机防御策略（非继承，使用完整自定义策略）。必填：version（先用 host_defense_policy_get 取得当前 version 防并发覆盖）、policy（完整策略对象）。scope 默认 host（单机覆盖）；group 作用于该主机所在分组（需 hostId 且建议传 scopeKey=group:组名 校验分组未漂移）；global 改全局默认策略。SSH 窗口秒数>=60、失败次数>=3、封禁秒数>=60。policy 字段：enabled、files、processes、loginAudit、banPrivate、ssh{windowSecs,maxFails,banSeconds,autoBan,ladder,hours,trusted}、exceptions[{ip,until}]、whitelist、watch、webRoots、honeypot{enabled,sshPort,httpDecoy,httpPort,autoBan,banThreshold,banWindowSecs,banSeconds,maxPerIp}（honeypot.autoBan 默认 false，仅观察记录；显式 true 才自动封禁）。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("目标主机 ID（scope 为 host/group 时必填）"), "scope": wafMcpStr("作用域 global/group/host，默认 host（hostId=0 时默认 global）"),
		"version": wafMcpInt("当前版本号（必填，乐观锁）"), "scopeKey": wafMcpStr("可选，作用域 key 如 group:web；传入则后端校验与当前分组一致"),
		"policy": wafMcpObj("完整策略对象（字段见说明）"),
	}, "version", "policy"), true, false, func(args map[string]any) (any, error) {
		scope, err := hdMcpPolicyScope(args)
		if err != nil {
			return nil, err
		}
		ver, err := hdMcpPolicyVersion(args)
		if err != nil {
			return nil, err
		}
		if args["policy"] == nil {
			return nil, errors.New("policy 必填")
		}
		var pol agent.HostDefensePolicy
		if err := wafMcpStrictDecode(args["policy"], &pol); err != nil {
			return nil, err
		}
		if pol.SSH.WindowSecs < 60 || pol.SSH.MaxFails < 3 || pol.SSH.BanSeconds < 60 {
			return nil, errors.New("SSH 防护阈值不能过低：windowSecs>=60、maxFails>=3、banSeconds>=60")
		}
		in := agent.PolicyChange{Scope: scope, ScopeKey: mcpStr(args, "scopeKey"), Version: &ver, Policy: pol}
		n, err := s.Agent.ChangeDefensePolicy(mcpUint(args, "hostId"), in)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "pushed": n, "scope": scope, "note": "pushed 为下发确认数，实际生效请用 host_defense_status 核对 policyState"}, nil
	})

	reg("host_defense_policy_inherit", "将某个网站/主机的单机策略或分组策略改为「跟随上级继承」（inherit=true）。scope 只能是 host 或 group（global 不可继承），需提供 hostId 和当前 version。恢复继承后策略取上级（分组或全局）的值。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "scope": wafMcpStr("host 或 group（必填，不能为 global）"),
		"version": wafMcpInt("当前版本号（必填，乐观锁）"), "scopeKey": wafMcpStr("可选，期望作用域 key"),
	}, "hostId", "scope", "version"), true, false, func(args map[string]any) (any, error) {
		scope := mcpStr(args, "scope")
		if scope != "host" && scope != "group" {
			return nil, errors.New("scope 必须是 host 或 group")
		}
		ver, err := hdMcpPolicyVersion(args)
		if err != nil {
			return nil, err
		}
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		in := agent.PolicyChange{Scope: scope, ScopeKey: mcpStr(args, "scopeKey"), Version: &ver, Inherit: true}
		n, err := s.Agent.ChangeDefensePolicy(id, in)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "pushed": n, "inherit": true, "note": "pushed 为下发确认数，实际生效请用 host_defense_status 核对 policyState"}, nil
	})

	reg("host_defense_policy_restore", "将某个作用域的策略回滚到其历史版本（restore 传历史 revision 行 ID，来自 host_defense_policy_get history=true 返回项的 id；仍创建新版本记录保留历史，带 version 乐观锁校验）。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（scope 为 host/group 时必填）"), "scope": wafMcpStr("global/group/host"), "version": wafMcpInt("当前版本号（必填）"),
		"restore": wafMcpInt("要恢复的历史版本 ID（必填，>0）"), "scopeKey": wafMcpStr("可选，期望作用域 key"),
	}, "version", "restore"), true, false, func(args map[string]any) (any, error) {
		scope, err := hdMcpPolicyScope(args)
		if err != nil {
			return nil, err
		}
		ver, err := hdMcpPolicyVersion(args)
		if err != nil {
			return nil, err
		}
		rid := mcpUint(args, "restore")
		if rid == 0 {
			return nil, errors.New("restore 必须大于 0")
		}
		in := agent.PolicyChange{Scope: scope, ScopeKey: mcpStr(args, "scopeKey"), Version: &ver, Restore: rid}
		n, err := s.Agent.ChangeDefensePolicy(mcpUint(args, "hostId"), in)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "pushed": n, "restoredFrom": rid, "note": "pushed 为下发确认数，实际生效请用 host_defense_status 核对 policyState"}, nil
	})

	reg("host_defense_policy_sync", "主动向指定主机重新下发当前期望防御策略（用于策略状态为 mismatch 或 Agent 刚上线后同步；不要求主机重连）。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"),
	}, "hostId"), true, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		n := s.Agent.PushDefensePolicy(id)
		return map[string]any{"ok": true, "hostId": id, "pushed": n, "online": s.Agent.Online(id), "note": "pushed 为下发确认数，实际生效请用 host_defense_status 核对 policyState"}, nil
	})

	reg("host_defense_ban", "在指定主机防火墙上手动封禁一个 IPv4/IPv6 地址（自动落到 v4/v6 集合，带 TTL 到期自动解封）。封禁时长秒数范围 60~604800（默认 3600 秒）。禁止封 CIDR/主机名。注意勿误封面板自身管理来源 IP。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "ip": wafMcpStr("要封禁的单个 IP 地址（必填）"),
		"seconds": wafMcpInt("封禁秒数（可选，60~604800，默认 3600）"),
	}, "hostId", "ip"), true, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		ip := strings.TrimSpace(mcpStr(args, "ip"))
		if net.ParseIP(ip) == nil {
			return nil, errors.New("ip 必须是合法的单个 IPv4 或 IPv6 地址（不支持 CIDR 或主机名）")
		}
		seconds := mcpInt(args, "seconds")
		if seconds <= 0 {
			seconds = 3600
		}
		if seconds < 60 {
			seconds = 60
		}
		if seconds > 7*24*3600 {
			seconds = 7 * 24 * 3600
		}
		out, err := s.Agent.BanIP(id, ip, seconds)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "hostId": id, "ip": ip, "seconds": seconds, "output": out}, nil
	})

	reg("host_defense_unban", "在指定主机防火墙上解除某个 IP 的临时封禁。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "ip": wafMcpStr("要解封的 IP 地址（必填）"),
	}, "hostId", "ip"), true, false, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		ip := strings.TrimSpace(mcpStr(args, "ip"))
		if net.ParseIP(ip) == nil {
			return nil, errors.New("ip 必须是合法的 IPv4 或 IPv6 地址")
		}
		out, err := s.Agent.UnbanIP(id, ip)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "hostId": id, "ip": ip, "output": out}, nil
	})

	reg("host_defense_remediate", "危险操作：在主机上执行安全处置并修改文件/权限（工具强制 Confirm=true 并写防御事件流水）。action 三选一：permissions（按最新审计发现修复文件权限）、quarantine（隔离发现的恶意/WebShell 文件）；这两个动作必须传 kind、index（该审计运行 findings 中的 index 字段）和 checkedAt（该审计运行的 checkedAt 原值，后端校验必须与最新有效审计一致，过期会报 action.stale 要求重新审计）；restore（按恢复点快照回滚），必须传 id（来自 host_defense_recovery_list 的恢复点 ID）。执行前先取得用户或确认策略授权。", wafMcpSchema(map[string]any{
		"hostId": wafMcpInt("主机 ID（必填）"), "action": wafMcpStr("处置动作：permissions / quarantine / restore（必填）"),
		"kind": wafMcpStr("审计类型（permissions/quarantine 必填，如 webshell）"), "index": wafMcpInt("发现项下标 index（permissions/quarantine 必填，从 0 开始）"),
		"checkedAt": wafMcpStr("该次审计运行的 checkedAt 时间字符串（permissions/quarantine 必填，防陈旧数据误操作）"),
		"id":        wafMcpStr("恢复快照/回滚 ID（action=restore 时必填，来自 host_defense_recovery_list）"),
	}, "hostId", "action"), true, true, func(args map[string]any) (any, error) {
		id, err := hdMcpScopeHost(args)
		if err != nil {
			return nil, err
		}
		action := mcpStr(args, "action")
		r := agent.Remediation{Action: action, Kind: mcpStr(args, "kind"), Index: mcpInt(args, "index"), ID: mcpStr(args, "id"), Confirm: true}
		switch action {
		case "permissions", "quarantine":
			if mcpStr(args, "kind") == "" {
				return nil, errors.New("kind 必填")
			}
			if _, ok := args["index"]; !ok {
				return nil, errors.New("index 必填")
			}
			cs := mcpStr(args, "checkedAt")
			if cs == "" {
				return nil, errors.New("checkedAt 必填（取自本次审计运行的 checkedAt）")
			}
			tm, err := time.Parse(time.RFC3339Nano, cs)
			if err != nil {
				tm, err = time.Parse(time.RFC3339, cs)
				if err != nil {
					return nil, errors.New("checkedAt 时间格式不正确")
				}
			}
			r.CheckedAt = tm
		case "restore":
			if mcpStr(args, "id") == "" {
				return nil, errors.New("action=restore 时 id 必填（先调用 host_defense_recovery_list）")
			}
		default:
			return nil, errors.New("action 只能是 permissions、quarantine 或 restore")
		}
		v, err := s.Agent.DefenseAction(id, r)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "result": v}, nil
	})
}
