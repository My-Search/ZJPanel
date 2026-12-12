package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/docker/docker/pkg/stdcopy"

	"zjpanel/backend/internal/cert"
	"zjpanel/backend/internal/model"
	sitePkg "zjpanel/backend/internal/site"
)

// registerMCPOpsTools 注册域级运维工具（应用/站点/证书/主机/防火墙/备份/端口转发）。
func (s *Server) registerMCPOpsTools() {
	s.regAppAdmin()
	s.regSiteAdmin()
	s.regCertAdmin()
	s.regHostAdmin()
	s.regFirewallAdmin()
	s.regBackupAdmin()
	s.regPortForwardAdmin()
	s.regMeshAdmin()
}

// ---------------- app_admin：应用（docker compose）全生命周期 ----------------

// resolveProjectID 解析应用标识：优先 projectId，其次 dir（目录）。
//
// 为什么两者都收：模型手里常常只有目录（刚用 host_exec 部署完、或从 app_admin list
// 里读到 dir），而多数 action 只认 projectId。以前传 dir 会得到「项目不存在」这种
// 看不出原因的报错，模型只能反复试。这里统一按目录反查一次，并在查不到时把
// 「先 scan」这条出路直接写进错误里。
func (s *Server) resolveProjectID(args map[string]any) (uint, error) {
	if pid := mcpUint(args, "projectId"); pid != 0 {
		return pid, nil
	}
	dir := mcpStr(args, "dir")
	if dir == "" {
		return 0, fmt.Errorf("需要 projectId（app_admin action=list 返回）；也可传 dir 由面板按目录反查")
	}
	var rec model.ComposeProject
	if err := s.db.Where("dir = ?", filepath.Clean(dir)).First(&rec).Error; err != nil {
		return 0, fmt.Errorf("目录 %s 尚未登记为应用：先执行 app_admin action=scan 同步 compose 根目录，"+
			"或用 action=import（dir+domain+port）导入并建站", dir)
	}
	return rec.ID, nil
}

// siteByDomain 按域名查站点（用于「站点已存在」时给出可执行的下一步）。
func (s *Server) siteByDomain(domain string) *model.Site {
	var st model.Site
	if err := s.db.Where("domain = ?", domain).First(&st).Error; err != nil {
		return nil
	}
	return &st
}

func (s *Server) regAppAdmin() {
	props := map[string]any{
		"projectId":   map[string]any{"type": "integer", "description": "应用项目 ID（app_admin list 返回）"},
		"dir":         map[string]any{"type": "string", "description": "compose 项目绝对目录（宿主机路径）；多数 action 可用它代替 projectId，面板按目录反查应用"},
		"file":        map[string]any{"type": "string", "description": "compose 文件名（空 = 一级；同目录 docker-compose.<name>.yml 为二级变体）"},
		"service":     map[string]any{"type": "string", "description": "compose 服务名"},
		"port":        map[string]any{"type": "string", "description": "服务发布端口（容器端口或 host:container 片段）"},
		"domain":      map[string]any{"type": "string", "description": "要绑定的站点域名"},
		"ssl":         map[string]any{"type": "boolean", "description": "是否开启 HTTPS"},
		"disabled":    map[string]any{"type": "boolean", "description": "set_disabled：true 停用 / false 恢复"},
		"op":          map[string]any{"type": "string", "enum": []string{"up", "down", "restart", "logs", "stop"}, "description": "action 动作：up/down/restart/logs 走 compose；stop 终止正在执行的任务"},
		"since":       map[string]any{"type": "integer", "description": "job：从第几行开始取日志，默认 0"},
		"containerId": map[string]any{"type": "string", "description": "容器 ID 或名称"},
		"tail":        map[string]any{"type": "integer", "description": "container_logs 行数，默认 100"},
		"siteIds":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "adopt：要关联到应用的已有网站 ID 列表"},
	}
	s.regDomainTool("app_admin", "app", "应用运维：扫描/导入 compose 应用、给应用加网站、声明同步、启停、查看任务日志、删除/恢复、容器操作", props, []mcpDomainAction{
		{Name: "list", Desc: "列出应用：含服务、关联网站与 siteCount、声明状态；siteCount=0 表示应用尚未归属任何网站"},
		{Name: "scan", Desc: "扫描 compose 根目录并同步项目记录", Mut: true},
		{Name: "parse", Desc: "只解析目录中的 compose 项目（不写库），用于导入前预览"},
		{Name: "hidden", Desc: "列出已从面板删除、可恢复的应用"},
		{Name: "import", Desc: "按目录导入应用并绑定一个反代站点（dir+domain+port）；域名已存在时返回 site_exists 与 adopt 指引", Mut: true},
		{Name: "add_site", Desc: "给已有应用再绑定一个网站（projectId 或 dir + domain + port/service）", Mut: true},
		{Name: "adoptable", Desc: "列出尚无应用归属的已有网站，疑似属于本应用的置顶（按端口/静态目录判定）"},
		{Name: "adopt", Desc: "把已有网站关联到应用（projectId 或 dir + siteIds；只补归属，不新建站点）", Mut: true},
		{Name: "port_suggestions", Desc: "列出本应用已发布但尚无站点的端口（新建站点候选项）"},
		{Name: "decl", Desc: "读取目录下的 zjpanel.json 声明文件（判断声明是否存在/站点是否同步）"},
		{Name: "import_decl", Desc: "按目录下 zjpanel.json 恢复应用与站点", Mut: true},
		{Name: "sync_decl", Desc: "按声明文件同步站点（projectId 或 dir）；无声明时返回 no_decl 并提示 write_decl", Mut: true},
		{Name: "write_decl", Desc: "把当前应用站点写入目录声明文件", Mut: true},
		{Name: "refresh", Desc: "重解析 compose 服务；上游端口失效时自动纠正", Mut: true},
		{Name: "set_disabled", Desc: "标记应用停用/恢复（只改运维状态，不动容器）", Mut: true},
		{Name: "action", Desc: "异步执行 compose up/down/restart/logs，返回 jobId；op=stop 终止正在跑的任务（projectId 或 dir）", Mut: true, Long: true},
		{Name: "job", Desc: "查看应用最近一次 compose 操作任务与日志（projectId 或 dir）"},
		{Name: "delete", Desc: "从面板删除应用并下线其全部站点（保留目录与声明，容器不动；projectId 或 dir）", Dest: true},
		{Name: "restore", Desc: "恢复已删除应用（解除隐藏标记；projectId 或 dir）", Mut: true},
		{Name: "container_list", Desc: "列出 Docker 容器"},
		{Name: "container_logs", Desc: "读取容器最近日志"},
		{Name: "container_action", Desc: "容器 start/stop/restart/remove", Dest: true},
	}, func(action string, args map[string]any) (string, error) {
		switch action {
		case "list":
			list, err := s.Compose.ListProjects()
			if err != nil {
				return "", err
			}
			return mcpJSON(list)
		case "parse":
			list, err := s.Compose.Scan()
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"projects": list})
		case "scan":
			list, err := s.Compose.SyncDB()
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "projects": list})
		case "hidden":
			list, err := s.Compose.HiddenProjects()
			if err != nil {
				return "", err
			}
			return mcpJSON(list)
		case "import":
			dir, domain, port := mcpStr(args, "dir"), mcpStr(args, "domain"), mcpStr(args, "port")
			if dir == "" || domain == "" || port == "" {
				return "", fmt.Errorf("import 需要 dir、domain、port")
			}
			st, err := s.Compose.Import(dir, mcpStr(args, "file"), mcpStr(args, "service"), port, domain, pfBool(args["ssl"]))
			if err != nil {
				// 「站点已存在」不是失败，而是「该域名已经建好了」：直接给出下一步动作，
				// 否则模型只能看到一句报错，反复重试 import 或改域名重建，把已有站点搞乱。
				if existing := s.siteByDomain(domain); existing != nil {
					return mcpJSON(map[string]any{
						"ok": false, "reason": "site_exists", "domain": domain,
						"siteId": existing.ID, "upstream": existing.Upstream,
						"composeProjectId": existing.ComposeProjectID,
						"hint": fmt.Sprintf("站点 %s 已存在（id=%d），无需重复创建。"+
							"若它属于本应用，用 app_admin action=adopt（projectId + siteIds=[%d]）补归属；"+
							"若它属于别的应用或想换域名，用 action=add_site 指定新域名。", domain, existing.ID, existing.ID),
					})
				}
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "site": st})
		case "add_site":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			domain, port := mcpStr(args, "domain"), mcpStr(args, "port")
			if domain == "" || port == "" {
				return "", fmt.Errorf("add_site 需要 domain、port")
			}
			var rec model.ComposeProject
			if err := s.db.First(&rec, pid).Error; err != nil {
				return "", fmt.Errorf("应用不存在")
			}
			st, err := s.Compose.Import(rec.Dir, mcpStr(args, "file"), mcpStr(args, "service"), port, domain, pfBool(args["ssl"]))
			if err != nil {
				if existing := s.siteByDomain(domain); existing != nil {
					return mcpJSON(map[string]any{
						"ok": false, "reason": "site_exists", "domain": domain,
						"siteId": existing.ID, "composeProjectId": existing.ComposeProjectID,
						"hint": fmt.Sprintf("站点 %s 已存在（id=%d）。要把它挂到本应用请用 action=adopt（projectId=%d, siteIds=[%d]）。",
							domain, existing.ID, pid, existing.ID),
					})
				}
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "site": st, "projectId": pid})
		case "adoptable":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			list, err := s.Compose.AdoptCandidates(pid)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"sites": list})
		case "adopt":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			ids := mcpUints(args, "siteIds")
			if len(ids) == 0 {
				return "", fmt.Errorf("adopt 需要 siteIds（网站 ID 数组）；可先用 action=adoptable 查看候选")
			}
			adopted, skipped, err := s.Compose.Adopt(pid, ids, mcpStr(args, "file"))
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "adopted": adopted, "skipped": skipped})
		case "port_suggestions":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			list, err := s.Compose.PortSuggestions(pid)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ports": list})
		case "decl":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			var rec model.ComposeProject
			if err := s.db.First(&rec, pid).Error; err != nil {
				return "", fmt.Errorf("应用不存在")
			}
			decl, err := s.Compose.ReadDecl(rec.Dir)
			if err != nil {
				return "", err
			}
			if decl == nil {
				return mcpJSON(map[string]any{"hasDecl": false, "dir": rec.Dir, "file": "zjpanel.json"})
			}
			return mcpJSON(map[string]any{"hasDecl": true, "decl": decl})
		case "import_decl":
			dir := mcpStr(args, "dir")
			if dir == "" {
				return "", fmt.Errorf("import_decl 需要 dir")
			}
			created, updated, err := s.Compose.ImportDecl(dir)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "created": created, "updated": updated})
		case "sync_decl":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			// 没有声明文件时 SyncDecl 会静默返回 0/0，模型会误以为「同步成功但没变化」。
			// 这里显式区分：先读一次声明，缺失就给出生成方式。
			var rec model.ComposeProject
			if err := s.db.First(&rec, pid).Error; err != nil {
				return "", fmt.Errorf("应用不存在")
			}
			decl, derr := s.Compose.ReadDecl(rec.Dir)
			if derr != nil {
				return "", derr
			}
			if decl == nil {
				return mcpJSON(map[string]any{
					"ok": false, "reason": "no_decl", "projectId": pid, "dir": rec.Dir,
					"hint": "目录下没有 zjpanel.json，没有可同步的声明。要按当前站点生成声明请用 action=write_decl；" +
						"要按声明恢复站点请先准备 zjpanel.json 再用 action=import_decl。",
				})
			}
			created, updated, warnings, err := s.Compose.SyncDecl(pid)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "created": created, "updated": updated, "warnings": warnings})
		case "write_decl":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			if err := s.Compose.WriteDecl(pid); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "refresh":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			msg, err := s.Compose.Refresh(pid)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "message": msg})
		case "set_disabled":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			if err := s.Compose.SetDisabled(pid, pfBool(args["disabled"])); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "action":
			op := mcpStr(args, "op")
			if op == "" {
				op = "up"
			}
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			if op == "stop" {
				if err := s.Compose.StopAction(pid, mcpStr(args, "file")); err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true, "stopped": true})
			}
			job, err := s.Compose.StartAction(pid, mcpStr(args, "file"), op)
			if err != nil {
				return "", err
			}
			v := job.View(0)
			return mcpJSON(map[string]any{"ok": true, "jobId": v.ID, "status": v.Status, "hint": "用 app_admin action=job 查询进度"})
		case "job":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			job := s.Compose.LatestJob(pid, mcpStr(args, "file"))
			if job == nil {
				return mcpJSON(map[string]any{"job": nil})
			}
			v := job.View(mcpInt(args, "since"))
			if len(v.Lines) > 200 {
				v.Lines = v.Lines[len(v.Lines)-200:]
			}
			return mcpJSON(map[string]any{"job": v})
		case "delete":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			domains, err := s.Compose.Remove(pid)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "removedSites": domains})
		case "restore":
			pid, err := s.resolveProjectID(args)
			if err != nil {
				return "", err
			}
			if err := s.Compose.Restore(pid); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "container_list":
			list, err := s.Docker.ContainersList()
			if err != nil {
				return "", err
			}
			return mcpJSON(list)
		case "container_logs":
			cid := mcpStr(args, "containerId")
			if cid == "" {
				return "", fmt.Errorf("container_logs 需要 containerId")
			}
			tail := "100"
			if t := mcpInt(args, "tail"); t > 0 {
				tail = fmt.Sprintf("%d", t)
			}
			r, tty, err := s.Docker.ContainerLogsHandle(cid, false, tail)
			if err != nil {
				return "", err
			}
			defer r.Close()
			var buf bytes.Buffer
			if tty {
				_, _ = io.Copy(&buf, r)
			} else {
				_, _ = stdcopy.StdCopy(&buf, &buf, r)
			}
			return buf.String(), nil
		case "container_action":
			cid, op := mcpStr(args, "containerId"), mcpStr(args, "op")
			if cid == "" || op == "" {
				return "", fmt.Errorf("container_action 需要 containerId、op")
			}
			if _, err := s.Docker.ContainerAction(cid, op); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "containerId": cid, "op": op})
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}

// ---------------- site_admin：站点与 nginx ----------------

func (s *Server) regSiteAdmin() {
	props := map[string]any{
		"siteId":           map[string]any{"type": "integer", "description": "站点 ID"},
		"domain":           map[string]any{"type": "string", "description": "域名"},
		"type":             map[string]any{"type": "string", "enum": []string{"proxy", "static"}, "description": "站点类型"},
		"upstream":         map[string]any{"type": "string", "description": "反代目标 host:port"},
		"root":             map[string]any{"type": "string", "description": "静态站点目录"},
		"ssl":              map[string]any{"type": "boolean", "description": "是否开启 HTTPS"},
		"sslCertPath":      map[string]any{"type": "string", "description": "手动证书文件路径（与 sslKeyPath 成对）"},
		"sslKeyPath":       map[string]any{"type": "string", "description": "手动私钥文件路径"},
		"sslCertInfoId":    map[string]any{"type": "integer", "description": "证书仓库中的证书 ID"},
		"composeProjectId": map[string]any{"type": "integer", "description": "关联网页应用 ID（可选）"},
		"maintenanceHtml":  map[string]any{"type": "string", "description": "站点级维护页 HTML（可选）"},
		"remark":           map[string]any{"type": "string", "description": "备注"},
		"state":            map[string]any{"type": "string", "enum": []string{"enable", "disable", "maintenance"}, "description": "set_state 目标状态"},
		"advanced":         map[string]any{"type": "boolean", "description": "set_advanced：是否进入高级 conf 模式"},
		"conf":             map[string]any{"type": "string", "description": "conf_save 的 nginx 配置原文"},
		"content":          map[string]any{"type": "string", "description": "维护页模板内容"},
	}
	s.regDomainTool("site_admin", "site", "站点运维：创建/修改/删除站点、启停与维护态、nginx conf 读写、高级模式、全局维护模板、nginx 测试/重载/重启", props, []mcpDomainAction{
		{Name: "list", Desc: "列出全部站点与探测状态"},
		{Name: "get", Desc: "查看单个站点详情"},
		{Name: "create", Desc: "创建站点（proxy/static，支持证书仓库或手动证书）", Mut: true},
		{Name: "update", Desc: "修改站点元数据并重建 conf", Mut: true},
		{Name: "delete", Desc: "删除站点（下线并删 conf）", Dest: true},
		{Name: "set_state", Desc: "切换 enable/disable/maintenance", Mut: true},
		{Name: "conf_get", Desc: "读取站点 nginx conf 原文"},
		{Name: "conf_save", Desc: "保存高级模式 conf 并测试重载（失败回滚）", Mut: true},
		{Name: "set_advanced", Desc: "切换高级 conf 模式", Mut: true},
		{Name: "maintenance_template_get", Desc: "读取全局维护页模板"},
		{Name: "maintenance_template_save", Desc: "保存全局维护页模板", Mut: true},
		{Name: "nginx_test", Desc: "执行 nginx -t 并重载", Mut: true},
		{Name: "nginx_reload", Desc: "测试并重载 nginx", Mut: true},
		{Name: "nginx_restart", Desc: "重启 nginx", Dest: true},
	}, func(action string, args map[string]any) (string, error) {
		switch action {
		case "list":
			list, err := s.Sites.List()
			if err != nil {
				return "", err
			}
			checks := s.Check.All()
			out := make([]map[string]any, 0, len(list))
			for _, it := range list {
				m := map[string]any{"id": it.ID, "domain": it.Domain, "type": it.Type, "upstream": it.Upstream,
					"root": it.Root, "ssl": it.SSL, "maintenance": it.Maintenance, "advanced": it.Advanced}
				if ci, ok := checks[it.Domain]; ok {
					m["status"], m["latencyMs"] = ci.Status, ci.LatencyMs
				}
				out = append(out, m)
			}
			return mcpJSON(out)
		case "get":
			var st model.Site
			if err := s.db.First(&st, mcpUint(args, "siteId")).Error; err != nil {
				return "", fmt.Errorf("站点不存在")
			}
			return mcpJSON(st)
		case "create":
			var req sitePkg.SaveReq
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			if req.Domain == "" {
				return "", fmt.Errorf("create 需要 domain")
			}
			st, err := s.Sites.Create(req)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "site": st})
		case "update":
			var req sitePkg.SaveReq
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			st, err := s.Sites.Update(mcpUint(args, "siteId"), req)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "site": st})
		case "delete":
			if err := s.Sites.Delete(mcpUint(args, "siteId")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "set_state":
			if err := s.Sites.SetState(mcpUint(args, "siteId"), mcpStr(args, "state")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "conf_get":
			conf, err := s.Sites.GetConf(mcpUint(args, "siteId"))
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"conf": conf})
		case "conf_save":
			conf := mcpStr(args, "conf")
			if conf == "" {
				return "", fmt.Errorf("conf_save 需要 conf")
			}
			if err := s.Sites.SaveConf(mcpUint(args, "siteId"), conf); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "set_advanced":
			if err := s.Sites.SetAdvanced(mcpUint(args, "siteId"), pfBool(args["advanced"])); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "maintenance_template_get":
			tpl, err := sitePkg.GlobalMaintenanceTemplate(s.cfg)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"template": tpl})
		case "maintenance_template_save":
			if err := sitePkg.SaveGlobalMaintenanceTemplate(s.cfg, mcpStr(args, "content")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "nginx_test", "nginx_reload":
			out, err := s.Nginx.Reload()
			if err != nil {
				return out, err
			}
			return mcpJSON(map[string]any{"ok": true, "output": out})
		case "nginx_restart":
			out, err := s.Nginx.Restart()
			if err != nil {
				return out, err
			}
			return mcpJSON(map[string]any{"ok": true, "output": out})
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}

// ---------------- cert_admin：证书任务/账户/凭证/证书仓库 ----------------

func (s *Server) regCertAdmin() {
	props := map[string]any{
		"taskId":          map[string]any{"type": "integer", "description": "证书任务 ID"},
		"id":              map[string]any{"type": "integer", "description": "记录 ID（save/delete/run_get/cert_info）"},
		"name":            map[string]any{"type": "string", "description": "任务/账户/凭证名称"},
		"domains":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "证书域名列表"},
		"challenge":       map[string]any{"type": "string", "enum": []string{"http", "dns"}, "description": "挑战类型"},
		"acmeAccountId":   map[string]any{"type": "integer", "description": "ACME 账户 ID"},
		"dnsCredentialId": map[string]any{"type": "integer", "description": "DNS 凭证 ID"},
		"renewDays":       map[string]any{"type": "integer", "description": "到期前 N 天续期，默认 20"},
		"cronSpec":        map[string]any{"type": "string", "description": "续期 cron"},
		"enabled":         map[string]any{"type": "boolean", "description": "是否启用"},
		"deployTargets":   map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "部署目标 [{type,config}]"},
		"force":           map[string]any{"type": "boolean", "description": "run：未到期也强制续签"},
		"email":           map[string]any{"type": "string", "description": "ACME 账户邮箱"},
		"type":            map[string]any{"type": "string", "enum": []string{"prod", "staging", "custom"}, "description": "ACME 环境"},
		"dirUrl":          map[string]any{"type": "string", "description": "自定义 ACME directory URL"},
		"keyPem":          map[string]any{"type": "string", "description": "ACME 账户私钥 PEM（留空自动生成）"},
		"provider":        map[string]any{"type": "string", "description": "DNS 提供商"},
		"config":          map[string]any{"type": "object", "description": "DNS 凭证配置键值"},
		"kind":            map[string]any{"type": "string", "enum": []string{"cert", "key"}, "description": "cert_info 读取证书或私钥"},
		"limit":           map[string]any{"type": "integer", "description": "runs 条数，默认 100"},
		"status":          map[string]any{"type": "string", "description": "runs 状态过滤（可选）"},
	}
	s.regDomainTool("cert_admin", "cert", "证书运维：任务增改删/立即签发/运行历史、ACME 账户、DNS 凭证、部署目标、证书仓库内容", props, []mcpDomainAction{
		{Name: "list", Desc: "列出证书任务与到期状态"},
		{Name: "get", Desc: "查看单个证书任务"},
		{Name: "save", Desc: "新建/修改证书任务并重排调度", Mut: true},
		{Name: "delete", Desc: "删除证书任务", Dest: true},
		{Name: "run", Desc: "异步执行签发/续期，返回 runId", Mut: true, Long: true},
		{Name: "run_get", Desc: "查看一次运行的状态与日志"},
		{Name: "runs", Desc: "列出运行历史"},
		{Name: "accounts_list", Desc: "列出 ACME 账户"},
		{Name: "account_save", Desc: "新建/修改 ACME 账户", Mut: true},
		{Name: "account_delete", Desc: "删除 ACME 账户", Dest: true},
		{Name: "credentials_list", Desc: "列出 DNS 凭证"},
		{Name: "credential_save", Desc: "新建/修改 DNS 凭证", Mut: true},
		{Name: "credential_delete", Desc: "删除 DNS 凭证", Dest: true},
		{Name: "targets", Desc: "列出部署目标类型"},
		{Name: "cert_info", Desc: "读取证书仓库中证书/私钥原文（私钥需 admin Key）", Scope: "admin"},
	}, func(action string, args map[string]any) (string, error) {
		switch action {
		case "list":
			var list []model.CertTask
			s.db.Order("id").Find(&list)
			items := make([]map[string]any, 0, len(list))
			for _, t := range list {
				m := map[string]any{
					"id": t.ID, "name": t.Name, "domains": t.DomainList(),
					"challenge": t.Challenge, "acmeAccountId": t.AcmeAccountID,
					"dnsCredentialId": t.DnsCredentialID, "renewDays": t.RenewDays,
					"cronSpec": t.CronSpec, "enabled": t.Enabled, "lastRunId": t.LastRunID,
				}
				if info := s.Cert.LatestCert(t.ID); info != nil {
					m["cert"] = map[string]any{"id": info.ID, "notAfter": info.NotAfter,
						"daysLeft": int(time.Until(info.NotAfter).Hours() / 24), "status": info.Status}
				}
				if next := s.Cert.NextRunTime(t.ID); !next.IsZero() {
					m["nextRunAt"] = next
				}
				items = append(items, m)
			}
			return mcpJSON(items)
		case "get":
			var t model.CertTask
			if err := s.db.First(&t, mcpUint(args, "taskId")).Error; err != nil {
				return "", fmt.Errorf("任务不存在")
			}
			return mcpJSON(t)
		case "save":
			var req struct {
				ID              uint                      `json:"id"`
				Name            string                    `json:"name"`
				Domains         []string                  `json:"domains"`
				Challenge       string                    `json:"challenge"`
				AcmeAccountID   uint                      `json:"acmeAccountId"`
				DnsCredentialID *uint                     `json:"dnsCredentialId"`
				RenewDays       int                       `json:"renewDays"`
				CronSpec        string                    `json:"cronSpec"`
				Enabled         bool                      `json:"enabled"`
				DeployTargets   []cert.DeployTargetConfig `json:"deployTargets"`
			}
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			if req.Name == "" || len(req.Domains) == 0 {
				return "", fmt.Errorf("save 需要 name 与 domains")
			}
			domainsJSON, _ := json.Marshal(req.Domains)
			var task model.CertTask
			if req.ID > 0 {
				if err := s.db.First(&task, req.ID).Error; err != nil {
					return "", fmt.Errorf("任务不存在")
				}
			}
			task.Name, task.Domains, task.Challenge = req.Name, string(domainsJSON), req.Challenge
			task.AcmeAccountID, task.DnsCredentialID = req.AcmeAccountID, req.DnsCredentialID
			task.RenewDays, task.CronSpec, task.Enabled = req.RenewDays, req.CronSpec, req.Enabled
			task.DeployTargets = s.Cert.EncodeTargets(req.DeployTargets)
			if err := s.db.Save(&task).Error; err != nil {
				return "", err
			}
			s.Cert.RescheduleTask(&task)
			return mcpJSON(map[string]any{"ok": true, "task": task})
		case "delete":
			if err := s.db.Delete(&model.CertTask{}, mcpUint(args, "id")).Error; err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "run":
			runID, err := s.Cert.StartTaskRun(mcpUint(args, "taskId"), pfBool(args["force"]))
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "runId": runID, "hint": "用 cert_admin action=run_get 查询进度"})
		case "run_get":
			var run model.CertRun
			if err := s.db.First(&run, mcpUint(args, "id")).Error; err != nil {
				return "", fmt.Errorf("运行记录不存在")
			}
			return mcpJSON(run)
		case "runs":
			limit := mcpInt(args, "limit")
			if limit <= 0 || limit > 500 {
				limit = 100
			}
			q := s.db.Order("id DESC").Limit(limit)
			if tid := mcpUint(args, "taskId"); tid > 0 {
				q = q.Where("task_id = ?", tid)
			}
			if st := mcpStr(args, "status"); st != "" {
				q = q.Where("status = ?", st)
			}
			var list []model.CertRun
			q.Find(&list)
			return mcpJSON(list)
		case "accounts_list":
			var list []model.AcmeAccount
			s.db.Order("id").Find(&list)
			return mcpJSON(list)
		case "account_save":
			var req struct {
				ID     uint   `json:"id"`
				Email  string `json:"email"`
				Type   string `json:"type"`
				DirURL string `json:"dirUrl"`
				KeyPEM string `json:"keyPem"`
			}
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			acct, err := s.Cert.SaveAccount(req.ID, req.Email, req.Type, req.DirURL, req.KeyPEM)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "account": acct})
		case "account_delete":
			if err := s.db.Delete(&model.AcmeAccount{}, mcpUint(args, "id")).Error; err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "credentials_list":
			var list []model.DnsCredential
			s.db.Order("id").Find(&list)
			return mcpJSON(list)
		case "credential_save":
			var req struct {
				ID       uint              `json:"id"`
				Name     string            `json:"name"`
				Provider string            `json:"provider"`
				Config   map[string]string `json:"config"`
			}
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			rec, err := s.Cert.SaveCredential(req.ID, req.Name, req.Provider, req.Config)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "credential": rec})
		case "credential_delete":
			if err := s.db.Delete(&model.DnsCredential{}, mcpUint(args, "id")).Error; err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "targets":
			return mcpJSON(s.Cert.Targets.List())
		case "cert_info":
			id := mcpUint(args, "id")
			kind := mcpStr(args, "kind")
			if kind == "" {
				kind = "cert"
			}
			data, err := s.Cert.CertContent(id, kind)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"id": id, "kind": kind, "content": string(data)})
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}
