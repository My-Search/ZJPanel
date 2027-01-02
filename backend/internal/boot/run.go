package boot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"
	"golang.org/x/crypto/ssh"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/backup"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/cert"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/cleanup"
	"zjpanel/backend/internal/compose"
	"zjpanel/backend/internal/docker"
	"zjpanel/backend/internal/edgewaf"
	httpapi "zjpanel/backend/internal/http"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/metrics"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/opsagent"
	"zjpanel/backend/internal/panelself"
	"zjpanel/backend/internal/paneltz"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin"
	"zjpanel/backend/internal/security"
	"zjpanel/backend/internal/sftp"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/sitecheck"
	"zjpanel/backend/internal/terminal"
	"zjpanel/backend/internal/update"
	"zjpanel/backend/internal/waf"
	"zjpanel/backend/internal/ws"
	browserplugin "zjpanel/backend/plugins/browser"
	"zjpanel/backend/plugins/cloudflare"
	"zjpanel/backend/plugins/cronjobs"
	"zjpanel/backend/plugins/dbadmin"
	"zjpanel/backend/plugins/webhooks"
)

// cronWrap robfig/cron 适配（CronLike 接口；entryID 以 any 传递）。
//
// robfig/cron 的时区在创建时固定，而面板时区允许在设置页修改，因此这里自己维护一张
// 任务表（稳定 uint64 ID，外部存放的 ID 不随重建变化），时区变更时用新位置重建调度器
// 并把已注册任务全部重排。
type cronWrap struct {
	mu      sync.Mutex
	c       *cron.Cron
	started bool
	seq     uint64
	jobs    map[uint64]*cronJob
}

type cronJob struct {
	spec  string
	fn    func()
	entry cron.EntryID
}

func newCronWrap(loc *time.Location) *cronWrap {
	return &cronWrap{c: cron.New(cron.WithLocation(loc)), jobs: map[uint64]*cronJob{}}
}

func (w *cronWrap) AddFunc(spec string, cmd func()) any {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	id := w.seq
	entry, err := w.c.AddFunc(spec, cmd)
	if err != nil {
		// 表达式由各调用方先校验；仍失败时只告警并返回可用 ID（不登记，Remove/Next 均为空操作）。
		slog.Warn("cron 表达式无效，任务未调度", "spec", spec, "err", err)
		return id
	}
	w.jobs[id] = &cronJob{spec: spec, fn: cmd, entry: entry}
	return id
}

func (w *cronWrap) RemoveByID(id any) {
	n, ok := id.(uint64)
	if !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	job := w.jobs[n]
	if job == nil {
		return
	}
	w.c.Remove(job.entry)
	delete(w.jobs, n)
}

// NextByID 查询任务下次执行时间（供证书任务列表展示）。
func (w *cronWrap) NextByID(id any) time.Time {
	n, ok := id.(uint64)
	if !ok {
		return time.Time{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	job := w.jobs[n]
	if job == nil {
		return time.Time{}
	}
	return w.c.Entry(job.entry).Next
}

func (w *cronWrap) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = true
	w.c.Start()
}

func (w *cronWrap) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = false
	w.c.Stop()
}

// SetLocation 面板时区变更后重建调度器：按新时区重排全部任务，已启动状态保持不变。
func (w *cronWrap) SetLocation(loc *time.Location) {
	w.mu.Lock()
	defer w.mu.Unlock()
	next := cron.New(cron.WithLocation(loc))
	for _, job := range w.jobs {
		entry, err := next.AddFunc(job.spec, job.fn)
		if err != nil {
			continue
		}
		job.entry = entry
	}
	if w.started {
		next.Start()
	}
	w.c.Stop()
	w.c = next
	slog.Info("面板时区已应用，定时任务按新时区重排", "timezone", loc.String(), "tasks", len(w.jobs))
}

// Run 面板启动入口：装配全部服务并监听 HTTP。
// 返回非 nil 表示致命错误（密钥/数据库/端口），调用方必须以非零码退出，
// 否则 systemd 等进程管理器无法区分「人为停止」与「启动失败」。
func Run() error {
	cfg := pkg.LoadConfig()
	cfg.EnsureDirs()

	key, err := pkg.EnsureSecretKey(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("主密钥初始化失败: %w", err)
	}
	box := pkg.NewSecretBox(key)

	db, err := OpenDB(cfg)
	if err != nil {
		return fmt.Errorf("数据库初始化失败: %w", err)
	}
	migrateCredentialV2(db, box, cfg.DataDir)
	// 语言偏好：在服务启动前灌入，确保面板重启后、首个请求前产生的通知/日志
	// 就使用保存的语言（手动强制，自动则沿用上次访问语言）。
	applyLocalePreference(db)
	// 面板时区：在 cron 装配前恢复，保证定时任务按用户时区解释表达式（未设置时沿用服务器本地时区）。
	applyTimezonePreference(db)
	site.EnsureDefaults(cfg)

	hub := ws.NewHub()
	eventBus := bus.New()

	// nginx / 站点 / 探测
	nginxSvc := nginx.New(cfg)
	siteSvc := site.New(cfg, db, nginxSvc)
	check := sitecheck.New(db, eventBus, hub)
	check.SetSiteStateProvider(func() map[string]sitecheck.SiteState {
		states := map[string]sitecheck.SiteState{}
		for _, st := range nginxSvc.ListSiteStates() {
			states[st.Domain] = sitecheck.SiteState{Enabled: st.Enabled, Maintenance: st.Maintenance}
		}
		return states
	})
	check.Start()
	composeSvc := compose.New(cfg, db, siteSvc, hub)
	// 站点变更 → 自动写回所属 compose 项目的 zjpanel.json（目录为事实来源）
	siteSvc.OnChange = func(st *model.Site) { composeSvc.WriteDeclForSite(st) }

	// 终端 / Docker
	termMgr := terminal.NewManager(db, box)
	dockerSvc := docker.New()
	// 关联已有网站时按「运行中容器发布端口」判疑似（Docker 不可用则降级为只按 compose 文件判定）
	composeSvc.SetContainerPortProvider(func() ([]compose.ContainerPort, error) {
		list, err := dockerSvc.ComposePortBindings()
		if err != nil {
			return nil, err
		}
		out := make([]compose.ContainerPort, 0, len(list))
		for _, p := range list {
			out = append(out, compose.ContainerPort{
				Project: p.Project, Dir: p.Dir, Name: p.Name, Public: p.Public, Private: p.Private,
			})
		}
		return out, nil
	})
	// 「一切安好」：按应用下全部容器（含已停止）的当前状态判定是否停用。
	composeSvc.SetContainerStatusProvider(func() ([]compose.ContainerStatus, error) {
		list, err := dockerSvc.ComposeContainers()
		if err != nil {
			return nil, err
		}
		out := make([]compose.ContainerStatus, 0, len(list))
		for _, c := range list {
			out = append(out, compose.ContainerStatus{
				Project: c.Project, Dir: c.Dir, Name: c.Name, State: c.State,
			})
		}
		return out, nil
	})
	// SSH 文件管理（按主机缓存的 SFTP 连接）
	sftpMgr := sftp.NewManager(db, box)
	defer sftpMgr.Close()

	// 指标 / 日志地图
	metricsSvc := metrics.New(db, hub)
	metricsSvc.Start()
	logmapSvc := logmap.New(cfg)

	// 安全中心：订阅日志做秒级判定（P0 观测）+ 策略下发（P1 处置）+ 自动封禁告警（P2）
	// 必须早于安全策略及站点的首次 reload，避免带入上一次异常退出留下的候选版本。
	edge, edgeErr := edgewaf.New(cfg, nginxSvc)
	if edgeErr != nil {
		slog.Error("实时 WAF 事件库不可用，保留现有防护策略", "err", edgeErr)
	} else {
		defer edge.Close()
		if err := edge.RecoverPending(); err != nil {
			slog.Error("实时 WAF 中断发布恢复失败，请核对运行版本", "err", err)
		}
	}
	securitySvc := security.New(cfg, logmapSvc, nginxSvc, hub, eventBus)
	// 请求地图「地区屏蔽/开放」开启真实拦截时，同步为安全中心 nginx geo 规则；
	// 启动前先灌入状态，随 Start 的首次 applyPolicy 一次下发。
	logmapSvc.SetMaskEnforcer(securitySvc.SetMaskEnforcement)
	// 「拦截未生效」原因反向供给请求地图摘要（GeoIP 缺失等），避免前端显示误导性的「拦截中」。
	logmapSvc.SetMaskWarningSource(securitySvc.MaskWarning)
	securitySvc.SetMaskState(logmapSvc.Mask())
	securitySvc.Start()

	// 未知域名拦截：conf.d/default.conf 作为 80/443 的 default_server 兜底——
	// 未匹配任何站点 server_name 的请求 80 直接 444 断开、443 在 TLS 握手阶段拒绝，
	// 不再回落到第一个加载的站点；老版本铺的「默认欢迎页」也在这里替换掉。
	// 用 SaveAndReload：nginx -t 不通过会自动回滚，不会把线上的 reload 搞挂。
	// 必须排在安全策略下发之后（站点 conf include 的 server.inc 此时才存在）。
	if conf, changed := site.PlanCatchAll(cfg); changed {
		if _, err := nginxSvc.SaveAndReload("nginx", "conf.d/default.conf", conf); err != nil {
			slog.Warn("未知域名拦截配置下发失败", "err", err)
		} else {
			slog.Info("已启用未知域名拦截（conf.d/default.conf）")
		}
	}

	// 面板反代站点的 conf 模板带流式数据面指令（关请求缓冲，避免上传落盘到容器）。
	// 模板升级后老站点 conf 不会自己变，这里对账一次；必须排在安全策略下发之后——
	// 站点 conf include 了 zjp-security/server.inc，首次启动该文件还没生成时 reload 会失败。
	changed := siteSvc.RefreshPanelProxyConfs()
	panelChanged := siteSvc.RefreshPanelSecurityInclude()
	if len(changed)+len(panelChanged) > 0 {
		domains := append(changed, panelChanged...)
		slog.Info("已刷新面板站点安全配置", "domains", strings.Join(domains, ","))
		if _, err := nginxSvc.Reload(); err != nil {
			slog.Warn("刷新面板站点配置后 reload 失败", "err", err)
		}
	}

	// WAF 规则引擎：对访问日志的 URI/查询串/UA/Referer 做内容级检测，
	// 命中后按 IP 累犯阶梯封禁，封禁批量交给安全中心下发（一次策略保存 + 一次 nginx reload）。
	// 命中记录持久化 SQLite（重启不丢），历史证据文件首启导入。
	wafSvc := waf.New(cfg, logmapSvc, db)
	if edgeErr != nil {
		wafSvc.ExceptionsUnavailable()
	} else if err := edge.BindExceptions(wafSvc.SetExceptions); err != nil {
		wafSvc.ExceptionsUnavailable()
		slog.Error("WAF 无法读取已发布的误报例外，内置日志规则暂仅观察", "err", err)
	}
	// 自动封禁开关只有一份：security/policy.json 的 autoBan。WAF 不再读自己的配置，
	// 避免 WAF 统计与安全中心返回互相矛盾的状态。
	wafSvc.SetBanPolicyFunc(securitySvc.BanPolicy)
	wafSvc.SetBanResults(func(reqs []waf.BanRequest) (map[string]string, error) {
		secReqs := make([]security.BanRequest, 0, len(reqs))
		for _, r := range reqs {
			secReqs = append(secReqs, security.BanRequest{
				BanEpoch: &r.BanEpoch, Site: r.Site, IP: r.IP, Minutes: r.Minutes, Reason: "WAF: " + r.Reason,
				Until: r.At.Add(time.Duration(r.Minutes) * time.Minute),
			})
		}
		return securitySvc.BanResults(secReqs)
	})
	wafSvc.Start()
	// 两个安全消费者注册后再读日志，避免首次扫描进入空闲档。
	logmapSvc.Start()
	defer wafSvc.Close()
	defer securitySvc.Close()
	defer logmapSvc.Close()

	// 主机 Agent 控制面：反向 WS 注册表 + token + 指令队列。
	agentSvc := agent.New(cfg, db, box, hub, eventBus)
	agentSvc.SetFirewallSiteChecker(check)
	// 主机页「终端」在无 SSH 凭据时走 Agent 交互 shell（Windows/macOS/Linux 通用）。
	termMgr.SetAgentShell(agentSvc)
	agentSvc.EnsureLocalHost()
	// 面板网络边界自检：内置浏览器里的 127.0.0.1 到底是宿主机还是容器自己，
	// 只能由面板自己判定（host 网络/直跑为宿主机，bridge/自定义网络为容器）。
	// 结论驱动「主机与面板同机」标记与 AI 提示词，启动时算一次即可。
	selfScope := panelself.Detect()
	slog.Info("面板网络边界", "containerized", selfScope.Containerized, "networkMode", selfScope.NetworkMode,
		"loopbackIsHost", selfScope.LoopbackIsHost, "detection", selfScope.Detection, "addrs", selfScope.Addrs)
	// 存量主机补算标记（含域名解析，放后台避免阻塞启动）。
	go func() {
		if err := panelself.Recompute(db, selfScope); err != nil {
			slog.Warn("重算主机面板标记失败", "err", err)
		}
	}()
	// 本机（单容器）前置云防火墙：进程重启后先回滚未确认变更，再恢复已确认规则。
	agentSvc.RestoreLocalFirewall()
	// 端口转发：本机进程内 Manager + 远程 Agent RPC；Firewall 放行由 pf_allow 局部刷新。
	portFwdSvc := initPortForward(cfg, db, agentSvc, eventBus)
	// 虚拟组网：mesh 控制面（虚拟 IP + 概览）+ relay 中继数据面（跨主机端口转发）。
	meshSvc, tunSvc := initMesh(db, agentSvc, portFwdSvc)
	// 防御检查定时跑并落库：即使没人打开页面，刷新后也有最近一次的审计结果。
	agentSvc.StartAuditScheduler(6 * time.Hour)

	// 证书管线（certd 式）
	cronSvc := newCronWrap(paneltz.Current())
	// 设置页切换时区 → 共享 cron 用新位置重建并重排全部任务（证书/备份/巡检/插件等自动跟随）。
	paneltz.Subscribe(cronSvc.SetLocation)
	certSvc := cert.New(cfg, db, box, eventBus, hub, cronSvc)
	certSvc.SetReloadFunc(siteSvc.ReloadNginx)
	certSvc.SetSSHDialer(func(hostID uint) (*ssh.Client, error) {
		return terminal.DialHostByID(db, box, hostID)
	})
	targets.RegisterBuiltins(certSvc.Targets, cfg, siteSvc.ReloadNginx,
		func(hostID uint) (*ssh.Client, error) { return terminal.DialHostByID(db, box, hostID) })
	certSvc.Start()

	// MCP 聚合注册表
	mcpReg := mcp.NewRegistry()
	mcpSrv := mcp.NewServer(mcpReg)

	// 统一通知（先于插件装配：插件 ctx.Notify 依赖它）
	notifySvc := notify.New(db, box, hub, eventBus)
	notifySvc.Start() // 订阅面板事件主题（cert/sitecheck/plugin）+ 每日过期清理
	agentSvc.SetDefenseHooks(logmapSvc.DefenseCountry, func(id uint, kind string) {
		notifySvc.Send("core", notify.Input{Type: "security.alert", Level: "warn", Title: i18n.L("defense.alert", map[string]any{"id": id}), Body: i18n.L("agent.event.kind."+kind, nil)})
	})
	agentSvc.StartLocalHoneypot(func(snippet string) {
		if err := securitySvc.SetHoneypotSnippet(snippet); err != nil {
			slog.Warn("蜜罐 Nginx 片段刷新失败", "err", err)
		}
	})
	siteSvc.SetHoneypotEnabled(securitySvc.HoneypotEnabled)
	defer agentSvc.CloseLocalHoneypot()
	agentSvc.StartDefenseMaintenance()
	// 安全中心严重事件 → 统一通知（同类事件 5 分钟内只推一次，由 security 内部节流）
	securitySvc.SetNotify(func(title, body string) {
		notifySvc.Send("core", notify.Input{Type: "security.alert", Level: "warn", Title: title, Body: body})
	})
	// WAF 高危命中（SQLi/XSS/RCE/webshell）→ 统一通知（服务内按 IP+规则 10 分钟节流）
	wafSvc.SetNotify(func(title, body string) {
		notifySvc.Send("core", notify.Input{Type: "waf.alert", Level: "warn", Title: title, Body: body})
	})

	// 插件运行时
	pluginMgr := plugin.New(cfg, db, box, eventBus, mcpReg, certSvc.DNS, certSvc.Targets,
		func(spec string, fn func()) any { return cronSvc.AddFunc(spec, fn) },
		func(id any) { cronSvc.RemoveByID(id) },
	)
	pluginMgr.SetNotify(notifySvc)
	notifySvc.SetTypeProvider(pluginMgr.NotifyTypeDecls)
	pluginMgr.SetHub(hub)
	// 插件的主机命令执行（SSHExec*）与终端/文件管理一致：Agent 在线优先走 Agent，否则回退 SSH。
	pluginMgr.SetAgent(agentSvc)
	pluginMgr.RegisterBuiltin(webhooks.New)
	pluginMgr.RegisterBuiltin(dbadmin.New)
	pluginMgr.RegisterBuiltin(cronjobs.New)
	pluginMgr.RegisterBuiltin(cloudflare.New)
	pluginMgr.RegisterBuiltin(browserplugin.New)
	pluginMgr.StartAll()
	pluginMgr.StartAutoUpdate()

	updater := update.New(cfg)
	// 启动结算：状态文件仍是 running 说明上次更新把进程/容器换掉了，按“运行版本 == 目标版本”
	// 判定成败，让页面（含重启后重新登录）能看到真实结果。必须先于 SelfHeal 执行。
	updater.OnBoot()
	// 启动自愈：容器环境固化 compose 镜像 tag + 清理本地旧镜像缓存，
	// 根治"面板更新后 down/up 回退旧版本"（异步，不阻塞启动）。
	go updater.SelfHeal()

	// 更新检查：每日 09:00 检查新版本，有更新即发统一通知
	cronSvc.AddFunc("0 9 * * *", func() {
		if info, err := updater.Check(); err == nil {
			if avail, _ := info["updateAvailable"].(bool); avail {
				latest, _ := info["latest"].(string)
				notifySvc.Send("core", notify.Input{
					Type: "panel.update", Level: "info",
					Title: i18n.L("notify.panel.update.title", map[string]any{"version": latest}),
					Body:  i18n.L("notify.panel.update.body", nil),
				})
			}
		}
	})

	// HTTP 服务。会话回查函数：按用户 ID 返回当前密码哈希指纹，
	// 使每个会话与签发时的凭据绑定（改密码/带外改库后旧会话立即失效）。
	auth := middleware.NewAuth(func(uid uint) (string, bool) {
		var u model.User
		if err := db.First(&u, uid).Error; err != nil {
			return "", false
		}
		return pkg.PwFingerprint(u.Password), true
	})
	srv := httpapi.NewServer(cfg, db, auth, hub, box)
	srv.Nginx = nginxSvc
	srv.Sites = siteSvc
	srv.Check = check
	srv.Compose = composeSvc
	srv.Term = termMgr
	srv.Sftp = sftpMgr
	srv.Docker = dockerSvc
	srv.Metrics = metricsSvc
	srv.Logmap = logmapSvc
	srv.Security = securitySvc
	srv.WAF = wafSvc
	srv.EdgeWAF = edge
	srv.Agent = agentSvc
	srv.PortForward = portFwdSvc
	srv.Mesh = meshSvc
	srv.MeshTunnel = tunSvc
	srv.Cert = certSvc
	srv.Updater = updater
	srv.Plugins = pluginMgr
	srv.Notify = notifySvc
	backupSvc := backup.New(cfg, db, box, hub, eventBus)
	backupSvc.MigrateLegacyRemoteKeep() // 旧 schedule.remoteKeep 一次性迁移到远程存储配置
	backupSvc.StartScheduler(cronSvc)   // 定时备份挂共享 cron，设置页可改频率并即时重排
	// 备份恢复可能回滚数据库 revision：恢复完成后让所有主机端口映射重新对账。
	backupSvc.SetOnRestoreComplete(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			// 恢复会整体回滚数据库：组网地址索引（隧道逐包查表用）必须先失效。
			meshSvc.ResetIndex()
			portFwdSvc.ResyncAll(ctx)
			_ = meshSvc.ResyncAll(ctx)
		}()
	})
	srv.Backup = backupSvc
	srv.MCPReg = mcpReg
	srv.MCPSrv = mcpSrv
	// AI 运维智能体：依赖 MCP 注册表（工具层）与统一通知（事件限流提醒），最后装配并启动
	opsAgentSvc := opsagent.New(db, box, hub, eventBus, mcpReg, notifySvc, agentSvc, sftpMgr, cfg.DataDir)
	opsAgentSvc.SetSiteServices(siteSvc, check)
	opsAgentSvc.SetApplicationServices(composeSvc, dockerSvc)
	defer opsAgentSvc.Close()
	opsAgentSvc.Start()
	opsAgentSvc.StartInspectScheduler(cronSvc) // 定时巡检挂共享 cron，设置页可改频率并即时重排
	srv.OpsAgent = opsAgentSvc
	// 全局定时清理：每日低峰跑一轮 + 启动补跑一次（各模块把过期数据清理实现为 Cleaner 注册进来，见 internal/cleanup）
	cleanupMgr := cleanup.New()
	cleanupMgr.Register(opsAgentSvc.SessionCleaner())   // 运维会话按保留天数清理（默认 30 天，设置页可改）
	cleanupMgr.Register(cleanup.NewAuditCleaner(db, 0)) // 审计日志保留 90 天
	cleanupMgr.Register(wafSvc.HitCleaner())            // WAF 访问日志命中按设置页日志保留天数清理（默认 7 天）
	if edge != nil {
		cleanupMgr.Register(edgewaf.LogCleaner(edge.Store, db)) // WAF 实时防护日志按设置页日志保留天数清理（默认 7 天）
	}
	cleanupMgr.Start(cronSvc, "30 3 * * *")
	srv.RegisterStatic(srv.Engine())
	srv.RegisterRoutes()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		portFwdSvc.Startup(ctx)
		meshStartup(meshSvc)
	}()

	addr := fmt.Sprintf(":%d", cfg.Port)
	slog.Info("ZJPanel 启动完成", "addr", addr, "data", cfg.DataDir, "version", update.CurrentVersion())
	httpSrv := &nethttp.Server{
		Addr:              addr,
		Handler:           srv.Engine(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	if srv.EdgeWAF != nil {
		go srv.EdgeWAF.Monitor(sigCtx, func(recovered bool) {
			level, key := "warn", "notify.waf.edge.degraded"
			if recovered {
				level, key = "info", "notify.waf.edge.recovered"
			}
			notifySvc.Send("core", notify.Input{Type: "security.alert", Level: level, Title: i18n.L("notify.waf.edge.title", nil), Body: i18n.L(key, nil)})
		})
	}
	var runErr error
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, nethttp.ErrServerClosed) {
			slog.Error("HTTP 服务退出", "err", err)
			runErr = err
		}
	case <-sigCtx.Done():
		slog.Info("收到退出信号，正在关闭面板")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	// 先回收插件运行时（浏览器等子进程随 OnShutdown 关闭），再停 cron。
	pluginMgr.StopAll()
	cronSvc.Stop()
	return runErr
}
