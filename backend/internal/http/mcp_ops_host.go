package httpapi

import (
	"fmt"
	"strings"
	"time"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/agentbin"
	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/terminal"
	"zjpanel/backend/internal/waf"
)

// ---------------- host_admin：主机接入/Agent/指标/防御基线 ----------------

func (s *Server) regHostAdmin() {
	props := map[string]any{
		"hostId":      map[string]any{"type": "integer", "description": "主机 ID"},
		"id":          map[string]any{"type": "integer", "description": "主机 ID（save/delete 等）"},
		"name":        map[string]any{"type": "string", "description": "主机名称"},
		"host":        map[string]any{"type": "string", "description": "SSH 地址"},
		"port":        map[string]any{"type": "integer", "description": "SSH 端口，默认 22"},
		"username":    map[string]any{"type": "string", "description": "SSH 用户名"},
		"authType":    map[string]any{"type": "string", "enum": []string{"password", "key"}, "description": "认证方式"},
		"password":    map[string]any{"type": "string", "description": "SSH 密码（落库前加密）"},
		"privateKey":  map[string]any{"type": "string", "description": "SSH 私钥 PEM（落库前加密）"},
		"passphrase":  map[string]any{"type": "string", "description": "私钥口令（落库前加密）"},
		"group":       map[string]any{"type": "string", "description": "主机分组"},
		"tags":        map[string]any{"type": "string", "description": "标签"},
		"install":     map[string]any{"type": "boolean", "description": "save 后立即通过 SSH 安装 Agent"},
		"panelUrl":    map[string]any{"type": "string", "description": "面板对外地址（Agent 从目标机回连用）"},
		"force":       map[string]any{"type": "boolean", "description": "强制作业"},
		"kind":        map[string]any{"type": "string", "enum": agent.AuditKinds, "description": "check 类型，默认 ssh"},
		"limit":       map[string]any{"type": "integer", "description": "events 条数，默认 20"},
		"policy":      map[string]any{"type": "object", "description": "defense_policy_save 的 HostDefensePolicy"},
		"eventId": map[string]any{"type":"integer","description":"防御事件 ID"},
        "checkKind":   map[string]any{"type": "string", "description": "兼容字段，等同 kind"},
		"description": map[string]any{"type": "string", "description": "备注"},
		"srcHostId":   map[string]any{"type": "integer", "description": "文件传输源主机 ID"},
		"dstHostId":   map[string]any{"type": "integer", "description": "文件传输目标主机 ID"},
		"srcPath":     map[string]any{"type": "string", "description": "源主机绝对路径（文件或目录）"},
		"dstPath":     map[string]any{"type": "string", "description": "目标主机绝对路径（可为目录）"},
		"srcIsDir":    map[string]any{"type": "boolean", "description": "srcPath 是目录时置 true，递归传输整棵目录"},
		"overwrite":   map[string]any{"type": "boolean", "description": "目标已存在时是否覆盖"},
		"transferId":  map[string]any{"type": "integer", "description": "文件传输任务 ID"},
	}
	s.regDomainTool("host_admin", "host", "主机运维：纳管/改配/删除主机、SSH 连通测试、认领、Agent 安装/卸载/升级、指标/事件/命令/基线检查、主动防御策略、主机间文件传输", props, []mcpDomainAction{
		{Name: "list", Desc: "列出全部主机与 Agent 状态"},
		{Name: "get", Desc: "查看单台主机详情、指标与最近检查"},
		{Name: "save", Desc: "新建/修改主机；install=true 时同步注入 Agent", Mut: true, Long: true},
		{Name: "delete", Desc: "删除主机记录（Agent 在线时拒绝）", Dest: true},
		{Name: "test", Desc: "测试 SSH 连通性"},
		{Name: "claim", Desc: "认领命令安装后回连的待认领主机", Mut: true},
		{Name: "agent_install", Desc: "通过 SSH 幂等安装/修复 Agent（需 panelUrl）", Mut: true, Long: true},
		{Name: "agent_uninstall", Desc: "卸载 Agent 并等待断连", Dest: true, Long: true},
		{Name: "agent_upgrade", Desc: "推送升级 Agent 到当前面板版本", Mut: true, Long: true},
		{Name: "metrics", Desc: "读取主机实时指标"},
		{Name: "events", Desc: "读取 Agent 最近事件"},
		{Name: "commands", Desc: "读取最近 Agent 命令记录"},
		{Name: "checks", Desc: "读取最近防御基线检查结果"},
		{Name: "check", Desc: "执行一次防御基线检查（只读审计）"},
		{Name:"defense_status",Desc:"读取主机防御健康与策略核验状态"},
        {Name:"defense_events",Desc:"按主机读取持久化安全事件，eventId 查看关联证据与处置轨迹"},
        {Name: "defense_policy_get", Desc: "读取主机主动防御策略"},
		{Name: "defense_policy_save", Desc: "保存并下发主动防御策略", Mut: true},
		{Name: "transfer_start", Desc: "在 A/B 主机间传输文件或目录（面板中转）", Mut: true, Long: true},
		{Name: "transfer_status", Desc: "查看文件传输任务进度"},
		{Name: "transfer_list", Desc: "列出最近文件传输任务"},
		{Name: "transfer_cancel", Desc: "取消进行中的文件传输", Mut: true},
	}, func(action string, args map[string]any) (string, error) {
		switch action {
		case "list":
			var hosts []model.SshHost
			s.db.Order("local desc, id").Find(&hosts)
			out := make([]map[string]any, 0, len(hosts))
			for _, h := range hosts {
				online := h.Local || s.Agent.Online(h.ID)
				out = append(out, map[string]any{
					"id": h.ID, "name": h.Name, "host": h.Host, "port": h.Port,
					"local": h.Local, "group": h.Group, "tags": h.Tags,
					"agentStatus": h.AgentStatus, "agentVersion": h.AgentVersion,
					"online": online, "claimed": h.Claimed,
					"outdated": agent.VersionNewer(buildinfo.Version, h.AgentVersion),
					"lastSeen": h.AgentLastSeen,
					"os":       h.OS, "osName": h.OSName, "osVersion": h.OSVersion, "osArch": h.OSArch,
					"kernel": h.Kernel, "deviceModel": h.DeviceModel, "cpuModel": h.CPUModel,
					"cores": h.Cores, "hostname": h.Hostname, "caps": h.AgentCaps,
				})
			}
			return mcpJSON(out)
		case "get":
			id := mcpUint(args, "hostId")
			var h model.SshHost
			if err := s.db.First(&h, id).Error; err != nil {
				return "", fmt.Errorf("主机不存在")
			}
			return mcpJSON(map[string]any{
				"host": h, "online": h.Local || s.Agent.Online(id),
				"metrics": s.Agent.LatestMetrics(id), "checks": s.Agent.LatestChecks(id),
			})
		case "save":
			var req struct {
				ID         uint   `json:"id"`
				Name       string `json:"name"`
				Host       string `json:"host"`
				Port       int    `json:"port"`
				Username   string `json:"username"`
				AuthType   string `json:"authType"`
				Password   string `json:"password"`
				PrivateKey string `json:"privateKey"`
				Passphrase string `json:"passphrase"`
				Group      string `json:"group"`
				Tags       string `json:"tags"`
				Install    bool   `json:"install"`
				PanelURL   string `json:"panelUrl"`
			}
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			h := model.SshHost{ID: req.ID}
			if req.ID > 0 {
				if err := s.db.First(&h, req.ID).Error; err != nil {
					return "", fmt.Errorf("主机不存在")
				}
			}
			if h.Local {
				h.Name, h.Group, h.Tags = req.Name, req.Group, req.Tags
				if err := s.db.Save(&h).Error; err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true, "id": h.ID})
			}
			if req.Host == "" {
				return "", fmt.Errorf("save 需要 host")
			}
			if req.Port <= 0 {
				req.Port = 22
			}
			if req.AuthType != "password" && req.AuthType != "key" {
				req.AuthType = "password"
			}
			h.Name, h.Host, h.Port, h.Username, h.AuthType = req.Name, req.Host, req.Port, req.Username, req.AuthType
			h.Group, h.Tags = req.Group, req.Tags
			if h.Name == "" {
				h.Name = req.Host
			}
			if req.Password != "" {
				h.PasswordEnc = s.box.SealCtx(pkg.CtxSSHPassword, req.Password)
			}
			if req.PrivateKey != "" {
				h.PrivateKeyEnc = s.box.SealCtx(pkg.CtxSSHPrivateKey, req.PrivateKey)
			}
			if req.Passphrase != "" {
				h.PassphraseEnc = s.box.SealCtx(pkg.CtxSSHPassphrase, req.Passphrase)
			}
			if h.AgentStatus == "" {
				h.AgentStatus = "none"
			}
			// 与 HTTP 保存一致：SSH 手工录入不是「待认领」，claimed 只描述命令安装。
			if req.ID == 0 {
				h.Claimed = true
			}
			if err := s.db.Save(&h).Error; err != nil {
				return "", err
			}
			resp := map[string]any{"ok": true, "id": h.ID}
			if req.Install {
				base := strings.TrimRight(strings.TrimSpace(req.PanelURL), "/")
				if base == "" {
					return "", fmt.Errorf("install=true 需要显式 panelUrl（MCP 无请求来源可推断）")
				}
				out, err := s.installAgent(h.ID, base)
				resp["output"] = out
				if err != nil {
					resp["ok"], resp["error"] = false, err.Error()
				}
			}
			return mcpJSON(resp)
		case "delete":
			id := mcpUint(args, "id")
			var h model.SshHost
			if err := s.db.First(&h, id).Error; err != nil {
				return "", fmt.Errorf("主机不存在")
			}
			if h.Local {
				return "", fmt.Errorf("内置本机不可删除")
			}
			if s.Agent.Online(id) {
				return "", fmt.Errorf("Agent 仍在线：请先 agent_uninstall 并确认断连后再删除")
			}
			if s.Agent.ActiveForHost(id) {
				return "", fmt.Errorf("该主机有进行中的文件传输，请等待完成或取消后再删除")
			}
			if err := s.db.Delete(&model.SshHost{}, id).Error; err != nil {
				return "", err
			}
			_ = s.db.Where("host_id = ?", id).Delete(&model.HostCheck{}).Error
            s.Agent.CleanupDefense(id,false)
			return mcpJSON(map[string]any{"ok": true})
		case "test":
			client, err := terminal.DialHostByID(s.db, s.box, mcpUint(args, "hostId"))
			if err != nil {
				return mcpJSON(map[string]any{"ok": false, "error": err.Error()})
			}
			_ = client.Close()
			return mcpJSON(map[string]any{"ok": true})
		case "claim":
			if err := s.Agent.Claim(mcpUint(args, "hostId"), mcpStr(args, "name")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "agent_install":
			base := strings.TrimRight(strings.TrimSpace(mcpStr(args, "panelUrl")), "/")
			if base == "" {
				return "", fmt.Errorf("agent_install 需要显式 panelUrl")
			}
			out, err := s.installAgent(mcpUint(args, "hostId"), base)
			if err != nil {
				return mcpJSON(map[string]any{"ok": false, "output": out, "error": err.Error()})
			}
			return mcpJSON(map[string]any{"ok": true, "output": out})
		case "agent_uninstall":
			id := mcpUint(args, "hostId")
			if s.Agent.ActiveForHost(id) {
				return "", fmt.Errorf("该主机有进行中的文件传输，请等待完成或取消后再卸载")
			}
			res, err := s.Agent.Exec(id, "uninstall", nil, 20*time.Second)
			if err != nil {
				return "", err
			}
			if !res.OK {
				return "", fmt.Errorf("%s", res.Output)
			}
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) && s.Agent.Online(id) {
				time.Sleep(500 * time.Millisecond)
			}
			if s.Agent.Online(id) {
				return mcpJSON(map[string]any{"ok": true, "confirmed": false, "output": res.Output,
					"warning": "卸载指令已下发但 Agent 仍在线，请检查目标机 Agent 日志（Linux journalctl / macOS /var/log/zjagent.log / Windows %ProgramData%\\ZJPanel\\Agent\\agent.log）"})
			}
			s.Agent.MarkUninstalled(id)
			return mcpJSON(map[string]any{"ok": true, "confirmed": true, "output": res.Output})
		case "agent_upgrade":
			id := mcpUint(args, "hostId")
			if s.Agent.ActiveForHost(id) {
				return "", fmt.Errorf("该主机有进行中的文件传输，请等待完成或取消后再升级")
			}
			var h model.SshHost
			if err := s.db.First(&h, id).Error; err != nil {
				return "", fmt.Errorf("主机不存在")
			}
			goos, arch := hostGoosArch(h)
			sha, _, ok := agentbin.SHA(s.cfg, goos, arch)
			if !ok {
				return "", fmt.Errorf("面板未内置 %s/%s 的 Agent 二进制", goos, arch)
			}
			res, err := s.Agent.Exec(id, "upgrade", map[string]any{
				"path": "/api/agent/bin/os/" + goos + "/" + arch, "sha256": sha, "version": buildinfo.Version,
			}, 180*time.Second)
			if err != nil {
				return "", err
			}
			if !res.OK {
				return "", fmt.Errorf("%s", res.Output)
			}
			return mcpJSON(map[string]any{"ok": true, "output": res.Output})
		case "metrics":
			id := mcpUint(args, "hostId")
			m := s.Agent.LatestMetrics(id)
			return mcpJSON(map[string]any{"online": s.Agent.Online(id), "metrics": m})
		case "events":
			limit := mcpInt(args, "limit")
			if limit <= 0 {
				limit = 20
			}
			return mcpJSON(localizeHostEvents(s.Agent.RecentEvents(mcpUint(args, "hostId"), limit), i18n.LastSeen()))
		case "commands":
			var cmds []model.AgentCommand
			s.db.Where("host_id = ?", mcpUint(args, "hostId")).Order("created_at desc").Limit(30).Find(&cmds)
			return mcpJSON(cmds)
		case "checks":
			return mcpJSON(s.Agent.LatestChecks(mcpUint(args, "hostId")))
		case "check":
			kind := mcpStr(args, "kind")
			if kind == "" {
				kind = "ssh"
			}
			payload, err := s.Agent.Audit(mcpUint(args, "hostId"), kind)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"kind": kind, "result": payload})
		case "defense_status":
            id:=mcpUint(args,"hostId"); v,err:=s.Agent.DefensePolicy(id,"host",false);if err!=nil{return "",err};return mcpJSON(map[string]any{"health":s.Agent.DefenseReport(id),"expectedHash":v.Hash,"source":v.Source})
        case "defense_events":
            id:=mcpUint(args,"hostId");if id==0{return "",fmt.Errorf("hostId required")}
            if key:=mcpUint(args,"eventId");key>0 {d,err:=s.Agent.DefenseDetail(id,key);if err!=nil{return "",err};return mcpJSON(d)}
            limit:=mcpInt(args,"limit");if limit<=0{limit=20};page,err:=s.Agent.DefenseEvents(id,agent.DefenseFilter{Limit:limit});if err!=nil{return "",err};return mcpJSON(page)
        case "defense_policy_get":
			return mcpJSON(s.Agent.GetDefensePolicy())
		case "defense_policy_save":
			var pol agent.HostDefensePolicy
			raw := args
			if v, ok := args["policy"].(map[string]any); ok {
				raw = v
			}
			if err := mcpDecode(raw, &pol); err != nil {
				return "", err
			}
			n, err := s.Agent.SaveDefensePolicy(pol)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "pushed": n})
		case "transfer_start":
			overwrite := false
			if v, ok := args["overwrite"].(bool); ok {
				overwrite = v
			}
			// srcIsDir 只是提前拦截旧 Agent；实际类型仍以源 Agent 的 stat 结果为准。
			srcIsDir := false
			if v, ok := args["srcIsDir"].(bool); ok {
				srcIsDir = v
			}
			job, err := s.Agent.StartTransfer(
				mcpUint(args, "srcHostId"), mcpUint(args, "dstHostId"),
				mcpStr(args, "srcPath"), mcpStr(args, "dstPath"), overwrite, srcIsDir,
			)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "transfer": job})
		case "transfer_status":
			job, err := s.Agent.GetTransfer(mcpUint(args, "transferId"))
			if err != nil {
				return "", fmt.Errorf("传输任务不存在")
			}
			return mcpJSON(job)
		case "transfer_list":
			return mcpJSON(map[string]any{"transfers": s.Agent.ListTransfers(50)})
		case "transfer_cancel":
			if err := s.Agent.CancelTransfer(mcpUint(args, "transferId")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}

// ---------------- firewall_admin：主机防火墙 + 安全中心 + WAF ----------------

func (s *Server) regFirewallAdmin() {
	props := map[string]any{
		"hostId":            map[string]any{"type": "integer", "description": "主机 ID"},
		"enabled":           map[string]any{"type": "boolean", "description": "apply：是否启用托管"},
		"confirmTimeoutSec": map[string]any{"type": "integer", "description": "apply：确认超时（秒），超时自动回滚"},
		"force":             map[string]any{"type": "boolean", "description": "apply/takeover：强制执行"},
		"allowConflict":     map[string]any{"type": "boolean", "description": "apply：允许接管冲突规则"},
		"rules":             map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "apply：规则 [{proto,portSpec,sourceCidr,comment,enabled,order}]"},
		"revision":          map[string]any{"type": "integer", "description": "confirm：revision"},
		"limit":             map[string]any{"type": "integer", "description": "revisions 条数，默认 30"},
		"ip":                map[string]any{"type": "string", "description": "ban/unban：IP 地址"},
		"seconds":           map[string]any{"type": "integer", "description": "ban：封禁秒数，默认 3600"},
		"value":             map[string]any{"type": "string", "description": "security_block/unblock：IP 或 CIDR"},
		"minutes":           map[string]any{"type": "integer", "description": "security_block：分钟，0=永久"},
		"reason":            map[string]any{"type": "string", "description": "security_block：原因"},
		"query":             map[string]any{"type": "string", "description": "waf_hits：关键词过滤（可选）"},
		"category":          map[string]any{"type": "string", "description": "waf_hits：攻击分类"},
		"ruleId":            map[string]any{"type": "string", "description": "waf_hits：规则 ID"},
		"site":              map[string]any{"type": "string", "description": "waf_hits：站点"},
	}
	s.regDomainTool("firewall_admin", "firewall", "安全与防火墙：主机 nftables 托管、规则应用/确认/回滚/接管/应急、封禁解封、安全中心态势/事件/封禁、WAF 统计与命中", props, []mcpDomainAction{
		{Name: "status", Desc: "主机防火墙执行器状态与封禁列表"},
		{Name: "config_get", Desc: "读取主机防火墙期望配置与规则"},
		{Name: "state_get", Desc: "读取主机防火墙完整状态（期望+实际）"},
		{Name: "revisions", Desc: "读取防火墙变更 revision 历史"},
		{Name: "proxy_ports", Desc: "读取 nginx 正在反代的端口（判断是否需对外放行）"},
		{Name: "apply", Desc: "一键应用防火墙策略（dedman 倒计时，危险动作）", Dest: true},
		{Name: "confirm", Desc: "确认本次应用，取消自动回滚", Mut: true},
		{Name: "rollback", Desc: "立即回滚到应用前现场", Dest: true},
		{Name: "takeover", Desc: "接管 ufw/firewalld", Dest: true},
		{Name: "panic", Desc: "应急清空并停用托管防火墙", Dest: true},
		{Name: "ban", Desc: "在主机防火墙封禁 IP（带 TTL）", Mut: true},
		{Name: "unban", Desc: "解除主机防火墙封禁", Mut: true},
		{Name: "security_overview", Desc: "面板安全中心态势快照"},
		{Name: "security_events", Desc: "最近安全事件流"},
		{Name: "security_block", Desc: "在面板 nginx 层封禁 IP/CIDR", Mut: true},
		{Name: "security_unblock", Desc: "解除面板 nginx 层封禁", Mut: true},
		{Name: "waf_stats", Desc: "WAF 统计与规则"},
		{Name: "waf_hits", Desc: "WAF 最近命中日志"},
	}, func(action string, args map[string]any) (string, error) {
		switch action {
		case "status":
			st, err := s.Agent.FirewallState(mcpUint(args, "hostId"))
			if err != nil {
				return "", err
			}
			return mcpJSON(st.Agent)
		case "config_get":
			cfg, err := s.Agent.GetFirewallConfig(mcpUint(args, "hostId"))
			if err != nil {
				return "", err
			}
			return mcpJSON(cfg)
		case "state_get":
			st, err := s.Agent.FirewallState(mcpUint(args, "hostId"))
			if err != nil {
				return "", err
			}
			return mcpJSON(st)
		case "revisions":
			list, err := s.Agent.FirewallRevisions(mcpUint(args, "hostId"), mcpInt(args, "limit"))
			if err != nil {
				return "", err
			}
			return mcpJSON(list)
		case "proxy_ports":
			ports, err := s.Agent.ProxyPorts(mcpUint(args, "hostId"))
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"proxiedPorts": ports})
		case "apply":
			var req agent.FirewallApplyRequest
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			out, err := s.Agent.ApplyFirewall(mcpUint(args, "hostId"), req)
			if err != nil {
				return "", err
			}
			return mcpJSON(out)
		case "confirm":
			out, err := s.Agent.ConfirmFirewall(mcpUint(args, "hostId"), int64(mcpInt(args, "revision")))
			if err != nil {
				return "", err
			}
			return mcpJSON(out)
		case "rollback":
			out, err := s.Agent.RollbackFirewall(mcpUint(args, "hostId"))
			if err != nil {
				return "", err
			}
			return mcpJSON(out)
		case "takeover":
			output, st, err := s.Agent.TakeoverFirewall(mcpUint(args, "hostId"), pfBool(args["force"]))
			if err != nil {
				return mcpJSON(map[string]any{"ok": false, "output": output, "error": err.Error()})
			}
			return mcpJSON(map[string]any{"ok": true, "output": output, "state": st})
		case "panic":
			output, err := s.Agent.PanicFirewall(mcpUint(args, "hostId"))
			if err != nil {
				return mcpJSON(map[string]any{"ok": false, "output": output, "error": err.Error()})
			}
			return mcpJSON(map[string]any{"ok": true, "output": output})
		case "ban":
			seconds := mcpInt(args, "seconds")
			if seconds <= 0 {
				seconds = 3600
			}
			msg, err := s.Agent.BanIP(mcpUint(args, "hostId"), mcpStr(args, "ip"), seconds)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "output": msg})
		case "unban":
			msg, err := s.Agent.UnbanIP(mcpUint(args, "hostId"), mcpStr(args, "ip"))
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "output": msg})
		case "security_overview":
			return mcpJSON(s.Security.Latest())
		case "security_events":
			limit := mcpInt(args, "limit")
			if limit <= 0 {
				limit = 50
			}
			if limit > 200 {
				limit = 200
			}
			return mcpJSON(s.Security.RecentEvents(limit))
		case "security_block":
			value := mcpStr(args, "value")
			minutes := mcpInt(args, "minutes")
			if minutes < 0 {
				minutes = 60
			}
			if err := s.Security.BlockIP(value, minutes, mcpStr(args, "reason"), false); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "value": value, "minutes": minutes})
		case "security_unblock":
			value := mcpStr(args, "value")
			if err := s.Security.UnblockIP(value); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "value": value})
		case "waf_stats":
			if s.WAF == nil {
				return "", fmt.Errorf("WAF 未装配")
			}
			return mcpJSON(s.WAF.Stat())
		case "waf_hits":
			if s.WAF == nil {
				return "", fmt.Errorf("WAF 未装配")
			}
			limit := mcpInt(args, "limit")
			if limit <= 0 || limit > 500 {
				limit = 100
			}
			return mcpJSON(s.WAF.Hits(waf.HitFilter{
				IP: mcpStr(args, "ip"), Category: mcpStr(args, "category"),
				RuleID: mcpStr(args, "ruleId"), Site: mcpStr(args, "site"), Limit: limit,
			}))
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}
