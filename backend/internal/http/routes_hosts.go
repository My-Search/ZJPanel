package httpapi

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/agentbin"
	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/panelself"
	"zjpanel/backend/internal/terminal"
)

// hostListStatus 让列表里的 agentStatus 与 online 布尔值保持同一语义：
// 连接已断时，即使 DB 还留着上一次 online，也必须返回 offline，否则前端标题
// 会显示「在线」、防御页却按 online=false 禁用全部检查。
// browserOS 按 User-Agent 猜当前浏览器所在系统，仅用于命令安装弹窗默认 Tab。
func browserOS(ua string) string {
	u := strings.ToLower(ua)
	switch {
	case strings.Contains(u, "windows"):
		return "windows"
	case strings.Contains(u, "macintosh"), strings.Contains(u, "mac os"):
		return "darwin"
	case strings.Contains(u, "linux"), strings.Contains(u, "x11"):
		return "linux"
	}
	return ""
}

// hostGoosArch 解析主机平台：优先显式 os/arch 字段，旧库从 osArch（linux/amd64）回退。
func hostGoosArch(h model.SshHost) (string, string) {
	goos, arch := strings.TrimSpace(h.OS), ""
	if p := strings.SplitN(strings.TrimSpace(h.OSArch), "/", 2); len(p) == 2 {
		if goos == "" {
			goos = p[0]
		}
		arch = p[1]
	}
	if arch == "" {
		if strings.Contains(h.OSArch, "arm64") || strings.Contains(h.OSArch, "aarch64") {
			arch = "arm64"
		} else {
			arch = "amd64"
		}
	}
	if arch == "aarch64" {
		arch = "arm64"
	}
	if arch == "x86_64" {
		arch = "amd64"
	}
	if goos == "" {
		goos = "linux"
	}
	return goos, arch
}

// verifyAgentUpgrade 升级后校验：Agent 必须以新版本回连，否则明确报失败。
//
// 之前只要 Agent 回执「即将重启」就算成功。Windows 上辅助脚本一旦没跑起来，
// 主机上什么都没发生，界面上永远显示旧版本、也没有任何原因可查。
func (s *Server) verifyAgentUpgrade(hostID uint, from, to string) {
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Second)
		var cur model.SshHost
		if err := s.db.Select("agent_version").First(&cur, hostID).Error; err != nil {
			return
		}
		ver := strings.TrimSpace(cur.AgentVersion)
		// VersionNewer(to, ver) 为假即视为已到达（同版本或更新）。
		if !agent.VersionNewer(to, ver) {
			s.Agent.EmitEvent(hostID, agent.Event{Kind: "upgrade", Severity: "info",
				DetailCode:   "agent.event.upgrade_ok",
				DetailParams: map[string]any{"version": ver},
				Detail:       i18n.L("agent.event.upgrade_ok", map[string]any{"version": ver})})
			return
		}
	}
	s.Agent.EmitEvent(hostID, agent.Event{Kind: "upgrade", Severity: "warn",
		DetailCode:   "agent.event.upgrade_ineffective",
		DetailParams: map[string]any{"version": from},
		Detail:       i18n.L("agent.event.upgrade_ineffective", map[string]any{"version": from})})
}

// meshJoinByDefault 新建主机默认加入虚拟组网：先分配组网地址，再把期望态置为开启。
//
// 这里只写期望态、不向 Agent 下发：Agent 首次 hello 时 welcome 会带上 tunnel
// 字段自动建隧道，因此无需担心「主机还没装 Agent」的场景。
func (s *Server) meshJoinByDefault(hostID uint) {
	if s.Mesh == nil {
		return
	}
	if _, err := s.Mesh.EnsureMeshIP(hostID); err != nil {
		return // 地址池耗尽等：保持未开启，用户可稍后在组网视图手动开启
	}
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Updates(map[string]any{"tunnel_enabled": true, "tunnel_status": "pending"}).Error
	s.Mesh.ResetIndex()
}

// firstNonEmptyStr 返回第一个非空白字符串；全空时返回 fallback。
func firstNonEmptyStr(fallback string, vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return fallback
}

func hostListStatus(local, online bool, stored string) string {
	switch {
	case local:
		return "local"
	case online:
		return "online"
	case stored == "online":
		return "offline"
	case stored == "":
		return "none"
	default:
		return stored
	}
}

// registerHostRoutes 主机（终端 + Agent）与 Agent 侧端点。
// 一条主机记录同时服务「SSH 终端」和「受管主机」，不再有第二套清单。
func (s *Server) registerHostRoutes() {
	g := s.r.Group("/api/hosts", s.auth.Require())

	// 防火墙托管（策略/规则/应用/确认/回滚）单独一个文件，避免本文件继续膨胀。
	s.registerHostFirewallRoutes(g)
	s.registerDefenseRoutes(g)
	// 主机端口转发（TCP/UDP L4 用户态转发）。
	s.registerPortForwardRoutes(g)

	list := func(c *gin.Context) {
		var hosts []model.SshHost
		s.db.Order("local desc, id").Find(&hosts)
		scope := panelself.Current()
		items := make([]map[string]any, 0, len(hosts))
		for _, h := range hosts {
			online := h.Local || s.Agent.Online(h.ID)
			status := hostListStatus(h.Local, online, h.AgentStatus)
			name := h.Name
			if h.Local {
				if name == agent.LocalHostDefaultName {
					name = i18n.T(localeOf(c), "hosts.local_host", nil)
				} else {
					name += i18n.T(localeOf(c), "hosts.local_suffix", nil)
				}
			}
			items = append(items, map[string]any{
				"id": h.ID, "name": name, "host": h.Host, "port": h.Port,
				"username": h.Username, "authType": h.AuthType, "local": h.Local,
				"group": h.Group, "tags": h.Tags, "claimed": h.Claimed,
				"online": online, "defenseStatus": s.Agent.DefenseReport(h.ID).Status,
				"agentStatus": status, "agentVersion": h.AgentVersion, "agentProto": h.AgentProto,
				"osArch": h.OSArch, "remoteIp": h.RemoteIP, "lastSeen": h.AgentLastSeen,
				"os": h.OS, "osName": h.OSName, "osVersion": h.OSVersion, "kernel": h.Kernel,
				"deviceModel": h.DeviceModel, "cpuModel": h.CPUModel, "cores": h.Cores,
				"hostname": h.Hostname, "caps": h.AgentCaps, "meshIp": h.MeshIP,
				// 与面板同网络命名空间：浏览器可直接访问（宿主网络模式下即宿主机）。
				"netAddrs":          h.NetAddrs,
				"onPanelHost":       h.OnPanelHost,
				"panelHostOverride": h.PanelHostOverride,
				"browserReachable":  panelself.BrowserReachable(&h, scope),
				"tunnelEnabled":     h.TunnelEnabled, "tunnelStatus": h.TunnelStatus,
				"tunnelName": h.TunnelName, "tunnelError": h.TunnelError,
				"outdated":     h.AgentStatus != "none" && h.AgentStatus != "local" && h.AgentVersion != "" && agent.VersionNewer(buildinfo.Version, h.AgentVersion),
				"panelVersion": buildinfo.Version,
			})
		}
		c.JSON(http.StatusOK, items)
	}
	g.GET("", list)

	// 面板自检结论：loopbackIsHost 为真时，内置浏览器里的 127.0.0.1 就是宿主机。
	// 前端用它解释主机徽标，AI 提示词也引用同一结论。
	g.GET("/net-scope", func(c *gin.Context) {
		c.JSON(http.StatusOK, panelself.Current())
	})

	// 人工改判「这台主机与面板同网络命名空间」：0 自动、1 强制是、-1 强制否。
	// 自动判定依赖 IP/域名与 Agent 上报地址，域名解析或特殊网络下可能不准。
	g.POST("/:id/panel-host", func(c *gin.Context) {
		var req struct {
			Override *int `json:"override"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Override == nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		v := *req.Override
		if v < -1 || v > 1 {
			fail(c, http.StatusBadRequest, "hosts.panel_host_invalid", nil)
			return
		}
		id := idParam(c)
		var h model.SshHost
		if err := s.db.First(&h, id).Error; err != nil {
			fail(c, http.StatusBadRequest, "hosts.not_found", gin.H{"id": id})
			return
		}
		if err := s.db.Model(&model.SshHost{}).Where("id = ?", id).Update("panel_host_override", v).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "hosts.save_failed", err)
			return
		}
		if err := panelself.MarkHost(s.db, panelself.Current(), id); err != nil {
			slog.Warn("重算主机面板标记失败", "host", id, "err", err)
		}
		if err := s.db.First(&h, id).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "hosts.save_failed", err)
			return
		}
		s.audit(c, "host.panel_host", fmt.Sprintf("%s override=%d", h.Name, v))
		c.JSON(http.StatusOK, gin.H{
			"ok": true, "onPanelHost": h.OnPanelHost,
			"browserReachable": panelself.BrowserReachable(&h, panelself.Current()),
		})
	})

	// 创建/更新主机。install=true 时立即通过 SSH 注入 Agent。
	// 主机页与终端页共用这一套保存入口：SSH 主机和纯 Agent 主机（authType=none）都在这里维护。
	g.POST("", func(c *gin.Context) {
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
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		// 先取已有记录：是否要求 host、认证方式怎么归一，都取决于这条记录本身。
		h := model.SshHost{ID: req.ID}
		if req.ID > 0 {
			if err := s.db.First(&h, req.ID).Error; err != nil {
				fail(c, http.StatusBadRequest, "hosts.not_found", gin.H{"id": req.ID})
				return
			}
		}
		previousGroup := h.Group
		reqHost := strings.TrimSpace(req.Host)
		// 纯 Agent 主机（authType=none，含命令安装尚无 SSH 地址的记录）：只允许改名字、分组、标签，
		// 不参与 SSH 凭据逻辑。要补 SSH 凭据必须显式把认证方式切到 password/key，走下面的正常分支。
		pureAgent := req.ID > 0 && !h.Local && h.AuthType == "none" && (req.AuthType == "" || req.AuthType == "none")
		if h.Local || pureAgent {
			// 内置本机 / 纯 Agent 主机把空凭据写回去会变成半残的「password」主机，
			// 之后测试连接/装 Agent 全部失败，所以只更新元信息。
			h.Name, h.Group, h.Tags = req.Name, req.Group, req.Tags
			if h.Name == "" {
				h.Name = firstNonEmptyStr(i18n.L("hosts.unnamed", nil), h.Hostname, h.Host)
			}
			if err := s.db.Save(&h).Error; err != nil {
				failErr(c, http.StatusInternalServerError, "hosts.save_failed", err)
				return
			}
			_ = panelself.MarkHost(s.db, panelself.Current(), h.ID)
			if previousGroup != h.Group && s.Agent.Online(h.ID) {
				go s.Agent.PushDefensePolicy(h.ID)
			}
			s.audit(c, "host.save", h.Name)
			c.JSON(http.StatusOK, gin.H{"ok": true, "id": h.ID})
			return
		}
		// 认证方式归一：只接受 password/key；新建不允许 none（纯 Agent 主机只来自命令安装），
		// 缺省/非法值沿用已有记录的方式（新建默认 password）。
		if req.AuthType == "none" {
			fail(c, http.StatusBadRequest, "hosts.auth_invalid", nil)
			return
		}
		authType := req.AuthType
		if authType != "password" && authType != "key" {
			authType = h.AuthType
			if authType != "password" && authType != "key" {
				authType = "password"
			}
		}
		if reqHost == "" {
			fail(c, http.StatusBadRequest, "hosts.host_required", nil)
			return
		}
		if req.Port <= 0 {
			req.Port = 22
		}
		username := strings.TrimSpace(req.Username)
		if username == "" {
			username = "root"
		}
		// 新建或切换认证方式后，库里必须立刻有对应凭据；编辑同一种方式时留空表示沿用已存凭据。
		if authType == "password" && req.Password == "" && h.PasswordEnc == "" {
			fail(c, http.StatusBadRequest, "hosts.password_required", nil)
			return
		}
		if authType == "key" && strings.TrimSpace(req.PrivateKey) == "" && h.PrivateKeyEnc == "" {
			fail(c, http.StatusBadRequest, "hosts.private_key_required", nil)
			return
		}
		h.Name, h.Host, h.Port, h.Username, h.AuthType = req.Name, reqHost, req.Port, username, authType
		h.Group, h.Tags = req.Group, req.Tags
		if h.Name == "" {
			h.Name = reqHost
		}
		applyHostSecretFields(s.box, &h, req.Password, req.PrivateKey, req.Passphrase)
		if h.AgentStatus == "" {
			h.AgentStatus = "none"
		}
		// SSH 手工录入的主机由用户自己创建，不存在「待认领」：claimed 只对
		// 命令安装（无 SSH 凭据、等 Agent 回连）有意义。更新时不覆盖已有值。
		if req.ID == 0 {
			h.Claimed = true
		}
		if err := s.db.Save(&h).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "hosts.save_failed", err)
			return
		}
		// 新建主机默认加入虚拟组网：分配组网地址并把期望态置为开启。
		// Agent 首次连上时由 welcome 下发自动建隧道；不需要的主机在组网视图里关掉即可。
		if req.ID == 0 && !h.Local {
			s.meshJoinByDefault(h.ID)
		}
		if previousGroup != h.Group && s.Agent.Online(h.ID) {
			go s.Agent.PushDefensePolicy(h.ID)
		}
		s.audit(c, "host.save", fmt.Sprintf("%s(%s)", h.Name, h.Host))

		// 新录入/改地址后重算「与面板同网络命名空间」：域名地址在这里解析一次，
		// 命中就把宿主机标记出来，AI 与前端可立即用内置浏览器访问 127.0.0.1。
		if err := panelself.MarkHost(s.db, panelself.Current(), h.ID); err != nil {
			slog.Warn("重算主机面板标记失败", "host", h.ID, "err", err)
		}
		_ = s.db.First(&h, h.ID).Error

		resp := gin.H{"ok": true, "id": h.ID,
			"onPanelHost":      h.OnPanelHost,
			"browserReachable": panelself.BrowserReachable(&h, panelself.Current()),
		}
		if req.Install {
			out, err := s.installAgent(h.ID, orPanelURL(c, req.PanelURL))
			resp["output"] = out
			if err != nil {
				resp["ok"] = false
				resp["error"] = i18n.LocalizeDetail(localeOf(c), i18n.Wrap(err, "hosts.install_failed", nil))
			}
		}
		c.JSON(http.StatusOK, resp)
	})

	g.DELETE("/:id", func(c *gin.Context) {
		id := idParam(c)
		var h model.SshHost
		if err := s.db.First(&h, id).Error; err != nil {
			fail(c, http.StatusBadRequest, "hosts.not_found", gin.H{"id": id})
			return
		}
		if h.Local {
			fail(c, http.StatusBadRequest, "hosts.local_delete_forbidden", nil)
			return
		}
		if s.Agent.Online(id) {
			fail(c, http.StatusBadRequest, "hosts.agent_still_online", nil)
			return
		}
		if s.Agent.ActiveForHost(id) {
			fail(c, http.StatusBadRequest, "hosts.transfer_active_delete", nil)
			return
		}
		if err := s.db.Delete(&model.SshHost{}, id).Error; err != nil {
			failErr(c, http.StatusBadRequest, "hosts.delete_failed", err)
			return
		}
		_ = s.db.Where("host_id = ?", id).Delete(&model.AgentBootstrap{}).Error
		_ = s.db.Where("host_id = ?", id).Delete(&model.HostMetricSample{}).Error
		s.Agent.CleanupDefense(id, false)
		// 删掉的主机把组网地址腾出来给新主机时，隧道地址索引必须立刻失效，
		// 否则包会继续按旧映射往已删除的主机 ID 转发（只会被丢弃）。
		if s.Mesh != nil {
			s.Mesh.ResetIndex()
		}
		s.audit(c, "host.delete", fmt.Sprintf("%s(%s)", h.Name, h.Host))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	g.POST("/:id/test", func(c *gin.Context) {
		client, err := terminal.DialHostByID(s.db, s.box, idParam(c))
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "hosts.test_failed", nil, gin.H{"ok": false}, err)
			return
		}
		_ = client.Close()
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 认领：命令安装的主机回连后，补名字并转正。
	g.POST("/:id/claim", func(c *gin.Context) {
		var req struct{ Name string }
		_ = c.ShouldBindJSON(&req)
		if err := s.Agent.Claim(idParam(c), req.Name); err != nil {
			failErr(c, http.StatusBadRequest, "hosts.claim_failed", err)
			return
		}
		s.audit(c, "host.claim", req.Name)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 通过 SSH 注入 Agent（幂等：重复执行只会校正配置并重启）。
	g.POST("/:id/agent/install", func(c *gin.Context) {
		var req struct{ PanelUrl string }
		_ = c.ShouldBindJSON(&req)
		out, err := s.installAgent(idParam(c), orPanelURL(c, req.PanelUrl))
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "hosts.install_failed", nil, gin.H{"ok": false, "output": out}, err)
			return
		}
		s.audit(c, "host.agent.install", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": out})
	})

	g.POST("/:id/agent/uninstall", func(c *gin.Context) {
		id := idParam(c)
		if s.Agent.ActiveForHost(id) {
			fail(c, http.StatusBadRequest, "hosts.transfer_active_uninstall", nil)
			return
		}
		res, err := s.Agent.Exec(id, "uninstall", nil, 20*time.Second)
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.uninstall_failed", err)
			return
		}
		if !res.OK {
			failWith(c, http.StatusBadRequest, "hosts.uninstall_failed", nil, gin.H{"output": res.Output})
			return
		}
		// Agent 先回 ack 再自删：等连接真正断开才算卸载成功，否则不删记录、不标已卸载。
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) && s.Agent.Online(id) {
			time.Sleep(500 * time.Millisecond)
		}
		if s.Agent.Online(id) {
			c.JSON(http.StatusOK, gin.H{
				"ok": true, "output": res.Output, "confirmed": false,
				"warning": i18n.T(localeOf(c), "hosts.uninstall_pending_warning", nil),
			})
			return
		}
		s.Agent.MarkUninstalled(id)
		s.audit(c, "host.agent.uninstall", c.Param("id"))
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": res.Output, "confirmed": true})
	})

	// 换绑：把这条主机记录改由另一台机器接管。
	//
	// 典型场景：旧机器要下线/重装系统，希望沿用它的名称、组网地址、端口转发与
	// 防火墙策略，而不是删记录重建再配一遍。这里的语义是「记录 = 一个管理对象，
	// 机器可以换」：作废旧机器凭据、清掉机器相关字段，发一条新的引导 token。
	// 新机器执行返回的安装命令后连上来即自动转正（hello 里 claimed=true）。
	g.POST("/:id/agent/rebind", func(c *gin.Context) {
		id := idParam(c)
		var req struct{ PanelUrl string }
		_ = c.ShouldBindJSON(&req)
		var h model.SshHost
		if err := s.db.First(&h, id).Error; err != nil {
			fail(c, http.StatusBadRequest, "hosts.not_found", gin.H{"id": id})
			return
		}
		if h.Local {
			fail(c, http.StatusBadRequest, "hosts.local_no_rebind", nil)
			return
		}
		if s.Agent.ActiveForHost(id) {
			fail(c, http.StatusBadRequest, "hosts.transfer_active_rebind", nil)
			return
		}

		// 1) 作废旧机器凭据并断开它（如果还在线）；隧道连接也要立刻关掉，
		//    否则新机器回连前面板还会把组网流量发给旧机器。
		s.Agent.ResetBinding(id)
		s.Agent.CleanupDefense(id, true)
		if s.MeshTunnel != nil {
			s.MeshTunnel.CloseHost(id)
		}

		// 2) 清空机器相关字段，保留管理态（名称/分组/标签/组网地址/隧道开关/
		//    端口转发/防火墙策略）。SSH 地址与凭据是机器绑定的，必须一起清掉，
		//    否则记录会变成「SSH 指向旧机器、Agent 来自新机器」的半残状态。
		tunnelStatus := "disabled"
		if h.TunnelEnabled {
			tunnelStatus = "pending" // 等新机器回连后由 welcome 重新建链
		}
		upd := map[string]any{
			"auth_type": "none", "host": "", "port": 0, "username": "",
			"password_enc": "", "private_key_enc": "", "passphrase_enc": "",
			"agent_status": "pending", "agent_id": "", "agent_version": "", "agent_proto": "",
			"agent_caps": "", "hostname": "", "os": "", "os_arch": "", "os_name": "", "os_version": "",
			"kernel": "", "device_model": "", "cpu_model": "", "cores": 0, "remote_ip": "",
			"agent_last_seen": nil, "claimed": false,
			// 旧机器的本机地址不再属于这条记录；新机器 hello 会重新上报并重算标记。
			"net_addrs": "", "on_panel_host": false,
			"tunnel_status": tunnelStatus, "tunnel_name": "", "tunnel_error": "",
			"tunnel_rx_bytes": 0, "tunnel_tx_bytes": 0,
		}
		if err := s.db.Model(&model.SshHost{}).Where("id = ?", id).Updates(upd).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "hosts.rebind_failed", err)
			return
		}
		// 3) 巡检结果与排队中的指令都属于旧机器，留着会误导「当前状态」
		//    或在新机器上执行旧机器的待办动作。
		s.Agent.CleanupDefense(id, true)
		_ = s.db.Where("host_id = ? AND status = ?", id, "queued").Delete(&model.AgentCommand{}).Error
		// 走势监控的历史采样属于旧机器，新机器从零开始统计。
		_ = s.db.Where("host_id = ?", id).Delete(&model.HostMetricSample{}).Error
		if s.Mesh != nil {
			s.Mesh.ResetIndex()
		}

		tok := s.Agent.IssueBootstrap(id)
		s.audit(c, "host.agent.rebind", h.Name)
		resp := s.agentInstallResponse(c, id, tok, req.PanelUrl)
		resp["name"] = h.Name
		resp["meshIp"] = h.MeshIP
		c.JSON(http.StatusOK, resp)
	})

	g.POST("/:id/agent/upgrade", func(c *gin.Context) {
		if s.Agent.ActiveForHost(idParam(c)) {
			fail(c, http.StatusBadRequest, "hosts.transfer_active_upgrade", nil)
			return
		}
		var h model.SshHost
		if err := s.db.First(&h, idParam(c)).Error; err != nil {
			fail(c, http.StatusBadRequest, "hosts.not_found", gin.H{"id": idParam(c)})
			return
		}
		if h.Local {
			fail(c, http.StatusBadRequest, "hosts.local_no_upgrade", nil)
			return
		}
		// 升级必须让 Agent 当场下载并重启；离线时 Exec 只会把指令排队然后等到超时，
		// 用户看到的就是「点了升级没反应」。这里直接给明确原因。
		if !s.Agent.Online(h.ID) {
			fail(c, http.StatusBadRequest, "hosts.agent_offline_upgrade", nil)
			return
		}
		goos, arch := hostGoosArch(h)
		sha, _, ok := agentbin.SHA(s.cfg, goos, arch)
		if !ok {
			fail(c, http.StatusBadRequest, "hosts.agent_binary_missing", gin.H{"goos": goos, "arch": arch})
			return
		}
		res, err := s.Agent.Exec(idParam(c), "upgrade", map[string]any{
			"path": "/api/agent/bin/os/" + goos + "/" + arch, "sha256": sha, "version": buildinfo.Version,
		}, 180*time.Second)
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.upgrade_failed", err)
			return
		}
		if !res.OK {
			failWith(c, http.StatusBadRequest, "hosts.upgrade_failed", nil, gin.H{"output": res.Output})
			return
		}
		s.audit(c, "host.agent.upgrade", c.Param("id"))
		// 回执只代表「指令收到了」。真正是否生效要看 Agent 是否以新版本回连，
		// 后台盯 3 分钟，失败写主机事件（Windows 上辅助脚本没跑起来时能一眼看到）。
		go s.verifyAgentUpgrade(h.ID, strings.TrimSpace(h.AgentVersion), buildinfo.Version)
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": res.Output})
	})

	g.GET("/:id/metrics", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"metrics": s.Agent.LatestMetrics(idParam(c)), "online": s.Agent.Online(idParam(c))})
	})

	// 指标历史（主机概览的「走势监控」）：Agent 心跳 15s 一行，默认最近 15 分钟。
	g.GET("/:id/metrics/history", func(c *gin.Context) {
		id := idParam(c)
		c.JSON(http.StatusOK, gin.H{
			"samples": s.Agent.MetricsHistory(id, intParam(c.DefaultQuery("minutes", "15"))),
			"online":  s.Agent.Online(id),
		})
	})

	// 进程列表：服务端排序/过滤/分页，Agent 侧采集；旧 Agent 无 processes 能力位时明确提示升级。
	g.GET("/:id/processes", func(c *gin.Context) {
		id := idParam(c)
		if id == 0 {
			fail(c, http.StatusBadRequest, "hosts.invalid_id", nil)
			return
		}
		if !s.Agent.Online(id) {
			fail(c, http.StatusBadRequest, "hosts.agent_offline_processes", nil)
			return
		}
		if !s.Agent.Supports(id, "processes") {
			fail(c, http.StatusBadRequest, "hosts.agent_too_old_processes", nil)
			return
		}
		list, err := s.Agent.Processes(id, processQuery(c), 20*time.Second)
		if err != nil {
			failErr(c, http.StatusBadGateway, "monitor.process_failed", err)
			return
		}
		c.JSON(http.StatusOK, list)
	})

	g.GET("/:id/events", func(c *gin.Context) {
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
		c.JSON(http.StatusOK, localizeHostEvents(s.Agent.RecentEvents(idParam(c), limit), localeOf(c)))
	})

	g.GET("/:id/commands", func(c *gin.Context) {
		var cmds []model.AgentCommand
		s.db.Where("host_id = ?", idParam(c)).Order("created_at desc").Limit(30).Find(&cmds)
		c.JSON(http.StatusOK, cmds)
	})

	// 远端主机只读目录浏览：跨主机文件传输的源/目标路径选择器用。
	// 由 Agent 的 fs_list 指令实现（受 Agent fileRoots 约束），面板只做转发与超时兜底。
	g.GET("/:id/fs/browse", func(c *gin.Context) {
		id := idParam(c)
		if id == 0 {
			fail(c, http.StatusBadRequest, "hosts.invalid_id", nil)
			return
		}
		if !s.Agent.Online(id) {
			fail(c, http.StatusBadRequest, "hosts.agent_offline_browse", nil)
			return
		}
		if !s.Agent.Supports(id, "browse") {
			fail(c, http.StatusBadRequest, "hosts.agent_too_old_browse", nil)
			return
		}
		res, err := s.Agent.FsList(id, strings.TrimSpace(c.Query("path")), "browse", 20*time.Second)
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.browse_failed", err)
			return
		}
		c.JSON(http.StatusOK, res)
	})

	// 主机防御检查：只读基线审计（不改系统配置）。
	// ssh=SSH 基线 accounts=账号 persistence=持久化 exposure=暴露面 webshell=后门特征
	// 结果落库：页面刷新后面板仍展示上一次检查，而不是退回「未检查」。
	g.GET("/:id/checks", func(c *gin.Context) {
		checks := s.Agent.LatestChecks(idParam(c))
		if checks == nil {
			fail(c, http.StatusInternalServerError, "hosts.check_failed", nil)
			return
		}
		c.JSON(http.StatusOK, localizedChecks(localeOf(c), checks))
	})

	g.POST("/:id/check/:kind", func(c *gin.Context) {
		kind := c.Param("kind")
		payload, err := s.Agent.Audit(idParam(c), kind)
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.check_failed", err)
			return
		}
		s.audit(c, "host.check."+kind, c.Param("id"))
		if r, ok := payload.(agentproto.AuditResult); ok {
			payload = localizedAudit(localeOf(c), r)
		}
		c.JSON(http.StatusOK, gin.H{"kind": kind, "result": payload})
	})

	// 主机防火墙状态与封禁列表（nftables 独立表 inet zjpanel）。
	// 本机与远程统一走控制面：本机由面板 runner 直查，远程由 zjagent 上报。
	g.GET("/:id/firewall", func(c *gin.Context) {
		st, err := s.Agent.FirewallState(idParam(c))
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.firewall_state_failed", err)
			return
		}
		c.JSON(http.StatusOK, st.Agent)
	})

	// 下发封禁：带 TTL，到期自动解封；IPv4/IPv6 自动落到 ban_v4 / ban_v6 集合。
	g.POST("/:id/bans", func(c *gin.Context) {
		var req struct {
			IP      string `json:"ip"`
			Seconds int    `json:"seconds"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		msg, err := s.Agent.BanIP(idParam(c), req.IP, req.Seconds)
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.ban_failed", err)
			return
		}
		s.audit(c, "host.ban", "host="+c.Param("id")+" ip="+req.IP)
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": msg})
	})

	g.DELETE("/:id/bans/:ip", func(c *gin.Context) {
		msg, err := s.Agent.UnbanIP(idParam(c), c.Param("ip"))
		if err != nil {
			failErr(c, http.StatusBadRequest, "hosts.unban_failed", err)
			return
		}
		s.audit(c, "host.unban", "host="+c.Param("id")+" ip="+c.Param("ip"))
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": msg})
	})

	// ---- 主机主动防御策略：全局一份，Agent 上线即下发（检测在 Agent，策略在面板） ----

	g.GET("/defense-policy", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Agent.GetDefensePolicy())
	})
	g.PUT("/defense-policy", func(c *gin.Context) {
		var pol agent.HostDefensePolicy
		if err := c.ShouldBindJSON(&pol); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		n, err := s.Agent.SaveDefensePolicy(pol)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "hosts.defense_policy_save_failed", err)
			return
		}
		s.audit(c, "host.defense-policy", i18n.L("audit.host_defense_policy", map[string]any{"n": n}))
		c.JSON(http.StatusOK, gin.H{"ok": true, "pushed": n})
	})

	// ---- Agent 侧端点（token 鉴权，不走登录态） ----

	s.r.GET("/api/agent/time", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ts": time.Now().Unix()})
	})

	// 安装脚本：由 token 定位主机；脚本可被用户审阅后执行。
	s.r.GET("/api/agent/install.sh", func(c *gin.Context) {
		tok := c.Query("token")
		hostID, _, ok := s.Agent.ResolveToken(tok)
		if !ok {
			c.String(http.StatusForbidden, "invalid token")
			return
		}
		script := agent.InstallScript(agent.ScriptParams{
			PanelURL: orPanelURL(c, c.Query("panel")), Token: tok, Version: buildinfo.Version,
			SHAs: agent.InstallSHAs(s.cfg),
		})
		c.Header("Content-Type", "text/x-shellscript; charset=utf-8")
		c.String(http.StatusOK, script)
		_ = hostID
	})

	// Windows 安装脚本：管理员 PowerShell 执行（irm ... | iex）。
	s.r.GET("/api/agent/install.ps1", func(c *gin.Context) {
		tok := c.Query("token")
		if _, _, ok := s.Agent.ResolveToken(tok); !ok {
			c.String(http.StatusForbidden, "invalid token")
			return
		}
		script := agent.InstallPowerShell(agent.ScriptParams{
			PanelURL: orPanelURL(c, c.Query("panel")), Token: tok, Version: buildinfo.Version,
			SHAs: agent.InstallSHAs(s.cfg),
		})
		c.Header("Content-Type", "text/plain; charset=utf-8")
		c.String(http.StatusOK, script)
	})

	// Agent 二进制：token 鉴权；SHA 由面板即时计算，升级指令里带过去校验。
	// 旧路由 :arch 固定 Linux，兼容老脚本/老 Agent；新路由 os/:goos/:arch 由面板生成。
	serve := func(c *gin.Context, goos, arch string) {
		tok := c.Query("token")
		if _, _, ok := s.Agent.ResolveToken(tok); !ok {
			c.String(http.StatusForbidden, "invalid token")
			return
		}
		if arch != "amd64" && arch != "arm64" {
			c.String(http.StatusBadRequest, "unsupported arch")
			return
		}
		bin, err := agentbin.Get(s.cfg, goos, arch)
		if err != nil {
			c.String(http.StatusServiceUnavailable, err.Error())
			return
		}
		c.Header("Content-Disposition", `attachment; filename="`+bin.Name+`"`)
		c.Header("X-Agent-SHA256", bin.SHA256)
		c.Header("X-Agent-Version", bin.Version)
		c.Data(http.StatusOK, "application/octet-stream", bin.Data)
	}
	s.r.GET("/api/agent/bin/:arch", func(c *gin.Context) { serve(c, "linux", c.Param("arch")) })
	s.r.GET("/api/agent/bin/os/:goos/:arch", func(c *gin.Context) {
		goos, arch := c.Param("goos"), c.Param("arch")
		if !agentbin.ValidTarget(goos, arch) {
			// 带上可用平台：客户端拼错 URL（如变量插值把 arch 写成 "=abc123"）时，
			// 这行正文会原样出现在安装脚本的报错里，比单说 unsupported platform 好定位。
			c.String(http.StatusBadRequest, i18n.T(localeOf(c), "hosts.unsupported_platform", map[string]any{
				"goos": goos, "arch": arch, "platforms": strings.Join(agentbin.List(s.cfg), ", "),
			}))
			return
		}
		serve(c, goos, arch)
	})

	// 反向连接：Agent 出站连面板。Origin 校验不适用（非浏览器），凭据在首帧 hello 里，
	// 不走 query（避免 token 落进 nginx/面板访问日志）。
	s.r.GET("/api/agent/ws", func(c *gin.Context) {
		// 兼容带 query token 的旧式调用（如脚本自检）；否则等待首帧 hello 认证。
		var hostID uint
		var bootstrap, haveTok bool
		if tok := c.Query("token"); tok != "" {
			var ok bool
			hostID, bootstrap, ok = s.Agent.ResolveToken(tok)
			if !ok {
				c.String(http.StatusForbidden, "invalid token")
				return
			}
			haveTok = true
		}
		conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		// fs_read 的文件内容（base64）走控制 WS 回传，默认 32KB 读取上限不够；
		// 与 Agent 侧同步放宽到 16MB（单文件原始上限 8MB）。
		conn.SetReadLimit(16 << 20)
		if haveTok {
			s.Agent.Serve(hostID, conn, bootstrap, c.ClientIP())
			return
		}
		s.Agent.ServeAuth(conn, c.ClientIP())
	})

	// 命令安装：先建一条「待认领」记录，再给一行命令。
	s.r.POST("/api/agent/register", s.auth.Require(), func(c *gin.Context) {
		var req struct {
			Name     string `json:"name"`
			Group    string `json:"group"`
			PanelURL string `json:"panelUrl"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		if req.Name == "" {
			req.Name = i18n.L("hosts.pending_claim", nil)
		}
		h := model.SshHost{Name: req.Name, AuthType: "none", Group: req.Group, AgentStatus: "pending", Claimed: false}
		if err := s.db.Create(&h).Error; err != nil {
			failErr(c, http.StatusInternalServerError, "hosts.register_failed", err)
			return
		}
		// 命令安装的主机同样默认加入组网：Agent 回连拿到 welcome 就会建隧道。
		s.meshJoinByDefault(h.ID)
		tok := s.Agent.IssueBootstrap(h.ID)
		s.audit(c, "host.agent.register", fmt.Sprintf("%d", h.ID))
		c.JSON(http.StatusOK, s.agentInstallResponse(c, h.ID, tok, req.PanelURL))
	})
}

// agentInstallResponse 生成「命令安装 / 换绑」共用的响应：引导 token + 三平台一行命令 + 脚本地址。
func (s *Server) agentInstallResponse(c *gin.Context, hostID uint, tok, panelURL string) gin.H {
	base := orPanelURL(c, panelURL)
	shURL := base + "/api/agent/install.sh?token=" + tok
	psURL := base + "/api/agent/install.ps1?token=" + tok
	commands := map[string]string{
		"linux":   fmt.Sprintf(`curl -fsSL "%s" | sudo sh`, shURL),
		"darwin":  fmt.Sprintf(`curl -fsSL "%s" | sudo sh`, shURL),
		"windows": fmt.Sprintf(`powershell -NoProfile -ExecutionPolicy Bypass -Command "irm '%s' | iex"`, psURL),
	}
	defaultOS := browserOS(c.GetHeader("User-Agent"))
	if defaultOS == "" {
		defaultOS = "linux"
	}
	return gin.H{
		"ok": true, "id": hostID, "token": tok,
		"command": commands[defaultOS], "commands": commands, "defaultOS": defaultOS,
		"scriptUrl": shURL, "psScriptUrl": psURL,
	}
}

// installAgent 通过 SSH 注入 Agent：探测架构 → 生成脚本 → 执行 → 输出回显。
func (s *Server) installAgent(hostID uint, panelURL string) (string, error) {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return "", fmt.Errorf("主机不存在")
	}
	if h.Local {
		return "", fmt.Errorf("内置本机不需要安装 Agent")
	}
	if s.Agent.ActiveForHost(hostID) {
		return "", fmt.Errorf("该主机有进行中的文件传输，请等待完成或取消后再安装/修复 Agent")
	}
	client, err := terminal.DialHostByID(s.db, s.box, hostID)
	if err != nil {
		return "", err
	}
	defer client.Close()

	// 探测平台：脚本虽能自检，但面板要先确认该平台二进制已内置，并给出明确错误。
	probe, err := agent.RunScript(client, `printf '__ZJ__%s %s\n' "$(uname -s 2>/dev/null)" "$(uname -m 2>/dev/null)"`)
	if err != nil {
		return probe, fmt.Errorf("探测目标机平台失败（Windows 主机请使用「命令安装」中的 PowerShell 命令）: %w", err)
	}
	var goos, arch string
	for _, line := range strings.Split(probe, "\n") {
		if strings.HasPrefix(line, "__ZJ__") {
			f := strings.Fields(strings.TrimPrefix(line, "__ZJ__"))
			if len(f) == 2 {
				goos, arch = strings.ToLower(f[0]), f[1]
			}
			break
		}
	}
	if goos == "" || arch == "" {
		return probe, fmt.Errorf("无法识别目标机平台（Windows 主机请使用「命令安装」中的 PowerShell 命令）")
	}
	switch goos {
	case "linux", "darwin":
	default:
		return probe, fmt.Errorf("SSH 注入仅支持 Linux/macOS；Windows 主机请使用「命令安装」中的 PowerShell 命令")
	}
	switch arch {
	case "x86_64", "amd64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64"
	default:
		return probe, fmt.Errorf("不支持的架构: %s", arch)
	}
	if _, _, ok := agentbin.SHA(s.cfg, goos, arch); !ok {
		return "", fmt.Errorf("面板未内置 %s/%s 的 Agent 二进制（请用正式镜像，或先运行 scripts/build-agents.sh）", goos, arch)
	}
	tok := s.Agent.IssueBootstrap(hostID)
	script := agent.InstallScript(agent.ScriptParams{
		PanelURL: panelURL, Token: tok, Version: buildinfo.Version, SHAs: agent.InstallSHAs(s.cfg),
	})
	out, err := agent.RunScript(client, script)
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Updates(map[string]any{"agent_status": "pending", "claimed": true})
	return out, err
}

// orPanelURL 推断面板地址：显式参数 > 请求来源。Agent 需要从目标机访问到这个地址。
func orPanelURL(c *gin.Context, explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimRight(strings.TrimSpace(explicit), "/")
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host
}
