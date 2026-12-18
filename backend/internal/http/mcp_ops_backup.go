package httpapi

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"zjpanel/backend/internal/backup"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	portforwardpanel "zjpanel/backend/internal/portforward/panel"
)

// ---------------- backup_admin：备份包/恢复/定时/远程/加密 ----------------

func (s *Server) regBackupAdmin() {
	props := map[string]any{
		"name":          map[string]any{"type": "string", "description": "备份包名称（backup_admin list 返回）"},
		"path":          map[string]any{"type": "string", "description": "备份包绝对路径（restore 用，name 与 path 二选一）"},
		"items":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "备份项；空=完整备份"},
		"jobId":         map[string]any{"type": "string", "description": "任务 ID（status 用；空=最近一次）"},
		"enabled":       map[string]any{"type": "boolean", "description": "定时/远程/加密开关"},
		"cron":          map[string]any{"type": "string", "description": "定时备份 cron"},
		"keep":          map[string]any{"type": "integer", "description": "本地保留份数（≥0；0=全部删除，1=仅保留最新一份）"},
		"uploadRemote":  map[string]any{"type": "boolean", "description": "打包后自动上传远程（手动与定时备份均生效）"},
		"kind":          map[string]any{"type": "string", "description": "远程存储类型 local/webdav/googledrive/onedrive"},
		"url":           map[string]any{"type": "string", "description": "WebDAV URL"},
		"username":      map[string]any{"type": "string", "description": "WebDAV 用户名"},
		"password":      map[string]any{"type": "string", "description": "远程密码"},
		"remoteDir":     map[string]any{"type": "string", "description": "远程目录"},
		"clientId":      map[string]any{"type": "string", "description": "OAuth Client ID"},
		"clientSecret":  map[string]any{"type": "string", "description": "OAuth Client Secret"},
		"remoteKeep":    map[string]any{"type": "integer", "description": "云端保留份数（≥1；1=仅保留最新一份）"},
		"cryptPassword": map[string]any{"type": "string", "description": "备份加密密码（crypt_save）"},
		"limit":         map[string]any{"type": "integer", "description": "status/jobs 返回条数，默认 50"},
	}
	s.regDomainTool("backup_admin", "backup", "备份运维：本地包清单、创建、任务状态、定时策略、恢复、删除、远程存储配置/测试/上传下载、加密配置", props, []mcpDomainAction{
		{Name: "items", Desc: "列出可备份项及合法取值"},
		{Name: "list", Desc: "列出本地备份包"},
		{Name: "status", Desc: "查看备份任务状态与日志（可按 jobId）"},
		{Name: "jobs", Desc: "列出最近备份任务"},
		{Name: "create", Desc: "异步生成备份包，返回 jobId", Mut: true, Long: true},
		{Name: "schedule_get", Desc: "读取定时备份配置"},
		{Name: "schedule_save", Desc: "保存定时备份配置", Mut: true},
		{Name: "restore", Desc: "从本地备份包异步恢复（会覆盖现有配置，需 confirm=true）", Dest: true, Long: true},
		{Name: "delete", Desc: "删除本地备份包", Dest: true},
		{Name: "remote_get", Desc: "读取远程存储配置（凭据脱敏）"},
		{Name: "remote_save", Desc: "保存远程存储配置", Mut: true},
		{Name: "remote_test", Desc: "测试远程存储连通性"},
		{Name: "upload_remote", Desc: "异步上传备份包到远程", Mut: true, Long: true},
		{Name: "download_remote", Desc: "异步从远程拉取备份包", Mut: true, Long: true},
		{Name: "crypt_get", Desc: "读取备份加密配置"},
		{Name: "crypt_save", Desc: "保存备份加密配置", Mut: true},
	}, func(action string, args map[string]any) (string, error) {
		switch action {
		case "items":
			return mcpJSON(map[string]any{"items": backup.ItemMetas(i18n.LastSeen())})
		case "list":
			list, err := s.Backup.List()
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"list": list})
		case "status":
			if jid := mcpStr(args, "jobId"); jid != "" {
				for _, v := range s.Backup.JobSummaries() {
					if v.ID == jid {
						return mcpJSON(map[string]any{"job": v})
					}
				}
				return "", fmt.Errorf("任务不存在: %s", jid)
			}
			jb := s.Backup.LatestJob()
			if jb == nil {
				return mcpJSON(map[string]any{"job": nil})
			}
			return mcpJSON(map[string]any{"job": jb.View(0)})
		case "jobs":
			return mcpJSON(map[string]any{"jobs": s.Backup.JobSummaries()})
		case "create":
			job, err := s.Backup.StartBuild(mcpStrings(args, "items"), backup.TriggerManual)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "jobId": job.ID, "hint": "用 backup_admin action=status 查询进度"})
		case "schedule_get":
			return mcpJSON(map[string]any{"schedule": s.Backup.ScheduleView(), "remote": s.Backup.RemoteConfigView()})
		case "schedule_save":
			var req backup.ScheduleConfig
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			v, err := s.Backup.SaveSchedule(req)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "schedule": v})
		case "restore":
			name, path := mcpStr(args, "name"), mcpStr(args, "path")
			if name != "" {
				p, err := s.Backup.OpenPath(name)
				if err != nil {
					return "", fmt.Errorf("备份包不存在: %s", name)
				}
				path = p
			}
			if path == "" {
				return "", fmt.Errorf("restore 需要 name 或 path")
			}
			// StartRestore 成功后删除临时包；先复制一份，绝不能把用户本地备份原件删掉。
			src, err := os.Open(path)
			if err != nil {
				return "", fmt.Errorf("读取备份包失败: %w", err)
			}
			defer src.Close()
			tmp, err := os.CreateTemp("", "zjpanel-restore-*")
			if err != nil {
				return "", err
			}
			tmpName := tmp.Name()
			if _, err := io.Copy(tmp, src); err != nil {
				tmp.Close()
				_ = os.Remove(tmpName)
				return "", fmt.Errorf("复制备份包失败: %w", err)
			}
			if err := tmp.Close(); err != nil {
				_ = os.Remove(tmpName)
				return "", err
			}
			job, err := s.Backup.StartRestore(tmpName, mcpStrings(args, "items"))
			if err != nil {
				_ = os.Remove(tmpName)
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "jobId": job.ID,
				"warning": "恢复会覆盖现有数据库/配置/应用目录，完成后建议重启面板并重载 nginx"})
		case "delete":
			if err := s.Backup.Delete(mcpStr(args, "name")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "remote_get":
			return mcpJSON(s.Backup.RemoteConfigView())
		case "remote_save":
			var req backup.RemoteConfig
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			if err := s.Backup.SaveRemote(req); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "remote_test":
			var req backup.RemoteConfig
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			if err := s.Backup.TestRemote(req); err != nil {
				return mcpJSON(map[string]any{"ok": false, "error": err.Error()})
			}
			return mcpJSON(map[string]any{"ok": true})
		case "upload_remote":
			job, err := s.Backup.StartUpload(mcpStr(args, "name"), backup.TriggerManual)
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "jobId": job.ID})
		case "download_remote":
			job, err := s.Backup.StartDownload(mcpStr(args, "name"))
			if err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true, "jobId": job.ID})
		case "crypt_get":
			return mcpJSON(s.Backup.CryptView())
		case "crypt_save":
			var req backup.CryptConfig
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			if pwd := mcpStr(args, "cryptPassword"); pwd != "" {
				req.Password = pwd
			}
			if req.Enabled && req.Password == "" && !s.Backup.CryptView().PasswordSet {
				return "", fmt.Errorf("启用加密必须提供 cryptPassword（或此前已设置过密码）")
			}
			if err := s.Backup.SaveCrypt(req); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}

// ---------------- portforward_admin：端口转发 ----------------

func (s *Server) regPortForwardAdmin() {
	props := map[string]any{
		"hostId":                     map[string]any{"type": "integer", "description": "主机 ID（跨主机转发时是入口主机）"},
		"id":                         map[string]any{"type": "integer", "description": "端口转发 ID"},
		"name":                       map[string]any{"type": "string", "description": "名称"},
		"enabled":                    map[string]any{"type": "boolean", "description": "是否启用"},
		"listenAddr":                 map[string]any{"type": "string", "description": "监听地址，默认 0.0.0.0"},
		"listenPort":                 map[string]any{"type": "integer", "description": "监听端口"},
		"protocol":                   map[string]any{"type": "string", "enum": []string{"tcp", "udp", "both"}, "description": "协议"},
		"targetAddr":                 map[string]any{"type": "string", "description": "目标地址，默认 127.0.0.1（跨主机时忽略，由面板按目标主机组网 IP 填充）"},
		"targetPort":                 map[string]any{"type": "integer", "description": "目标端口（跨主机时为目标主机本地端口）"},
		"dstHostId":                  map[string]any{"type": "integer", "description": "跨主机（组网中继）目标主机 ID；设置后即按组网中继转发：入口主机监听的连接经面板中继到目标主机。不填=只在 hostId 本机转发"},
		"dstAddr":                    map[string]any{"type": "string", "description": "跨主机时目标主机本地拨号地址，默认 127.0.0.1"},
		"sourceCidrs":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "允许来源 CIDR/IP"},
		"maxConns":                   map[string]any{"type": "integer", "description": "最大并发连接"},
		"proxyProtocol":              map[string]any{"type": "string", "enum": []string{"none", "v1", "v2"}, "description": "PROXY protocol"},
		"dropExistingOnTargetChange": map[string]any{"type": "boolean", "description": "目标变更时断开存量连接"},
		"riskAck":                    map[string]any{"type": "boolean", "description": "高危暴露确认"},
		"allowReservedPort":          map[string]any{"type": "boolean", "description": "允许占用保留端口"},
	}
	s.regDomainTool("portforward_admin", "portforward", "端口转发运维：列表、创建、修改、启停、删除、强制同步（TCP/UDP L4 用户态转发）", props, []mcpDomainAction{
		{Name: "list", Desc: "列出端口转发与运行状态（hostId 省略=全部主机）"},
		{Name: "create", Desc: "创建端口转发并下发（跨主机传 dstHostId）", Mut: true},
		{Name: "update", Desc: "修改端口转发并下发（跨主机传 dstHostId）", Mut: true},
		{Name: "toggle", Desc: "启用/停用并下发", Mut: true},
		{Name: "delete", Desc: "删除端口转发并关闭监听", Dest: true},
		{Name: "sync", Desc: "强制与 Agent 全量对账同步", Mut: true},
	}, func(action string, args map[string]any) (string, error) {
		if s.PortForward == nil {
			return "", fmt.Errorf("端口转发服务未装配")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		hostID := mcpUint(args, "hostId")
		switch action {
		case "list":
			if hostID > 0 {
				view, err := s.PortForward.List(ctx, hostID)
				if err != nil {
					return "", err
				}
				return mcpJSON(view)
			}
			var hosts []model.SshHost
			s.db.Order("local desc, id").Find(&hosts)
			out := make([]map[string]any, 0, len(hosts))
			for _, h := range hosts {
				view, err := s.PortForward.List(ctx, h.ID)
				if err != nil {
					out = append(out, map[string]any{"hostId": h.ID, "name": h.Name, "error": err.Error()})
					continue
				}
				out = append(out, map[string]any{"hostId": h.ID, "name": h.Name, "view": view})
			}
			return mcpJSON(out)
		case "create":
			var req portforwardpanel.CreateRequest
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			if req.ListenPort <= 0 || req.TargetPort <= 0 {
				return "", fmt.Errorf("create 需要 listenPort、targetPort")
			}
			item, err := s.PortForward.Create(ctx, hostID, req)
			if err != nil {
				return "", err
			}
			return mcpJSON(item)
		case "update":
			var req portforwardpanel.CreateRequest
			if err := mcpDecode(args, &req); err != nil {
				return "", err
			}
			item, err := s.PortForward.Update(ctx, hostID, mcpUint(args, "id"), req)
			if err != nil {
				return "", err
			}
			return mcpJSON(item)
		case "toggle":
			item, err := s.PortForward.Toggle(ctx, hostID, mcpUint(args, "id"))
			if err != nil {
				return "", err
			}
			return mcpJSON(item)
		case "delete":
			if err := s.PortForward.Delete(ctx, hostID, mcpUint(args, "id")); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		case "sync":
			if err := s.PortForward.ForceSync(ctx, hostID); err != nil {
				return "", err
			}
			return mcpJSON(map[string]any{"ok": true})
		default:
			return "", fmt.Errorf("未知 action: %s", action)
		}
	})
}
