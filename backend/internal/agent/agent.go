// Package agent 主机 Agent 控制面：反向 WebSocket 注册表、token 签发、指令队列与指标缓存。
//
// 设计要点：
//   - 检测与执行在宿主 Agent 侧，面板只做策略、审批与审计；
//   - Agent 出站连接面板，不需要在目标机开放入站端口；
//   - 指令带唯一 ID + ack，重复下发由 Agent 侧按 ID 去重（至少一次语义）。
package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"gorm.io/gorm"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/firewall/runner"
	"zjpanel/backend/internal/honeypot"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/panelself"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

// 共享通信类型位于 internal/agentproto：cmd/zjagent 只依赖该包，
// 避免把面板侧 GORM/WS/服务实现打进 Agent 二进制。
const Proto = agentproto.Proto

// ProtocolOK 协议兼容判断（当前只有一代，后续按主版本号比较）。
func ProtocolOK(v string) bool { return agentproto.ProtocolOK(v) }

// Metrics / Port / Event 保留包内别名，避免面板侧大量调用点改动。
type (
	Metrics = agentproto.Metrics
	Port    = agentproto.Port
	Event   = agentproto.Event
)

// securityEventKinds 会发布到事件总线（host.security）供 AI 运维订阅的安全类事件。
var securityEventKinds = map[string]bool{
	"ssh_bruteforce": true,
	"ssh_breakin":    true,
	"hp_ssh_login":   true,
	"hp_ssh_session": true,
	"hp_http_hit":    true,
	"hp_auto_ban":    true,
}

// quietKinds 高频只读指令：不落 agent_commands、不写事件流。
// fs_list 是路径选择器每次点目录都会触发的浏览动作，落库会把指令历史和
// 主机事件刷满（且 browse 目录名没有审计价值）；失败仍由调用方回显。
//
// portfwd_status 同理：端口转发 Tab 与组网总览每次刷新都会按主机读一次运行态。
// 它是读状态而不是动作，若照常落库并广播 host-event，订阅 host-event 的页面
// （主机页、组网页）就会「刷新→查状态→事件→再刷新」自激循环，表现为点一次
// 「重新同步」后页面一直刷新。
//
// relay_accept 是每条被转发的客户端连接都要下发一次的中继配对指令，属于数据面
// 内部握手而非管理动作；落库/广播会让一次网页加载产生几十条 agent_commands 和
// host-event，组网页面因此不断自激刷新，必须静默。
var quietKinds = map[string]bool{
	// 防御检查使用专用历史表；避免整份 JSON 证据进入通用事件环、命令队列和广播。
	"ssh_audit": true, "accounts_audit": true, "persistence_audit": true, "webshell_audit": true,
	"exposure_audit": true, "software_audit": true, "docker_audit": true, "system_audit": true,
	"defense_sessions": true,
	"defense_action":   true, // 交互式处置不得离线排队重放，独立记录操作历史
	"defense_policy":   true, // 仅当前期望有效，新连接重新解析策略
	"fs_list":          true,
	"fs_read":          true, // 文件内容不进 agent_commands（体积大且可能含敏感数据）
	"fs_manage":        true, // 文件面板操作（含文本内容）不落指令表，避免膨胀与敏感内容落库
	"fs_stream":        true, // 流式传输参数只含路径/ticket，且数据面走 HTTP 异步完成
	"processes":        true, // 进程页按秒轮询，落库/广播会造成自激刷新与指令历史膨胀
	"portfwd_status":   true,
	"relay_accept":     true,
}

type conn struct {
	c    *websocket.Conn
	mu   sync.Mutex
	done chan struct{} // serve 返回后关闭；换绑要等旧连接彻底停止写库再清字段

	// 控制面 RTT：tick 带 seq 下发，Agent 立即回 pong 带同一个 seq。
	// 存微秒，避免局域网 0ms 被误判为「没有测量」。
	rttUs atomic.Int64
	rttAt atomic.Int64 // 最近一次 pong 的墙钟纳秒
}

func (c *conn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.c.Write(ctx, websocket.MessageText, b)
}

type bootEntry struct {
	hostID  uint
	expires time.Time
}

type result struct {
	OK     bool
	Output string
	Error  string
}

// Service 控制面。所有对 DB 的写入都在这里，HTTP 层只做参数校验与审计。
type Service struct {
	defenseLocks    sync.Map // 按主机串行推送策略
	defenseNotified sync.Map // 主机告警按类别限频
	defenseReports  sync.Map // 仅缓存当前连接上报的、带接收时间的防御健康
	defenseTasks    sync.Map // 主机/类型 → 进行中的后台检查
	defenseGeo      func(string) string
	defenseNotify   func(uint, string)
	hpMu            sync.Mutex
	hpEngine        *honeypot.Engine
	hpSnippet       string
	hpSnippetCB     func(string)
	hpStop          chan struct{}
	hpClosed        bool
	cfg             *pkg.Config
	db              *gorm.DB
	box             *pkg.SecretBox
	hub             *ws.Hub
	bus             *bus.Bus // 事件总线：安全类事件转发给 AI 运维（opsagent）

	mu      sync.Mutex
	conns   map[uint]*conn
	boot    map[string]bootEntry
	metrics map[uint]*Metrics
	events  map[uint][]Event
	alive   map[uint]time.Time // 最近一次 hello/heartbeat，用于识别半开连接
	waiters map[string]chan result
	evSeq   int64

	// 自动升级去重：同一主机同一时刻只跑一次检测/下发
	upgrading map[uint]bool
	// 自动升级连续失败次数（内存态，重启清零）：用于指数退避拉长冷却窗口
	upgradeFails map[uint]int

	// 本机（容器内）防火墙执行器：单容器部署时直接操作宿主内核的 inet zjpanel。
	fwLocalOnce sync.Once
	fwLocal     *runner.Runner
	fwCheck     FirewallSiteChecker
	fwLocks     sync.Map // hostID → *sync.Mutex，串行化同主机的下发、确认和状态对账

	// portFwdSync 主机上线回调：由 boot 注入端口转发服务，触发全量 revision 对账。
	portFwdSync func(uint)
	// agentOnline 主机上线通用回调：由 boot 注入组网服务，补虚拟 IP 与规则对账。
	agentOnline func(uint)
	// portFwdRefresh 本机防火墙整表重建后刷新 pf_allow：由 boot 注入 local Manager。
	portFwdRefresh func() error

	// 主机间文件传输：活跃会话与一次性 ticket（内存态；任务元数据落 DB）。
	transferMu sync.Mutex
	transfers  map[uint]*transferSession
	tickets    map[string]transferTicket

	// 交互式终端：面板侧会话与 Agent shell 的桥接（按 hostID + 会话 ID 索引）。
	shellMu sync.Mutex
	shells  map[string]*ShellStream

	// 非交互命令执行：面板侧执行流（host_exec 的 Agent 通道），同为数据面桥接。
	execMu sync.Mutex
	execs  map[string]*ExecStream

	// tunnelStatus 隧道状态回报回调（由 boot 注入 mesh 服务）。
	tunnelStatus TunnelStatusHook

	// 主机指标历史：Agent 心跳里 15s 采一行的节流状态与上次清理时间。
	sampleMu sync.Mutex
	sampleAt map[uint]time.Time
	pruneAt  time.Time

	// 面板↔Agent 文件管理流式桥（内存态一次性 ticket + 活跃会话）。
	fsBridgeMu sync.Mutex
	fsBridge   map[string]*fsBridgeSession
}

// tunnelMTU 隧道 MTU，与 mesh 包保持一致（1420）。
const tunnelMTU = 1420

func New(cfg *pkg.Config, db *gorm.DB, box *pkg.SecretBox, hub *ws.Hub, eventBus *bus.Bus) *Service {
	s := &Service{
		cfg: cfg, db: db, box: box, hub: hub, bus: eventBus,
		conns:        map[uint]*conn{},
		boot:         map[string]bootEntry{},
		metrics:      map[uint]*Metrics{},
		events:       map[uint][]Event{},
		alive:        map[uint]time.Time{},
		waiters:      map[string]chan result{},
		upgrading:    map[uint]bool{},
		upgradeFails: map[uint]int{},
		transfers:    map[uint]*transferSession{},
		tickets:      map[string]transferTicket{},
		shells:       map[string]*ShellStream{},
		execs:        map[string]*ExecStream{},
		sampleAt:     map[uint]time.Time{},
	}
	s.failStaleTransfers()
	return s
}

// EnsureLocalHost 内置「本机」伪主机：承接面板容器内的本地 Shell，
// 让「主机」成为唯一入口；它没有 Agent，也不能被卸载/删除。
// LocalHostDefaultName 内置本机伪主机的默认名（落库数据，不随语言变化）；
// 界面展示时由 HTTP 层按当前语言本地化，用户改名后保留原名并补本地标记。
const LocalHostDefaultName = "本机"

func (s *Service) EnsureLocalHost() {
	var h model.SshHost
	if err := s.db.Where("local = ?", true).First(&h).Error; err == nil {
		// 历史行可能是加列前的（on_panel_host=0）：内置本机就是面板自己，下面一次性纠正。
		if !h.OnPanelHost {
			_ = s.db.Model(&model.SshHost{}).Where("id = ?", h.ID).Update("on_panel_host", true)
		}
		return
	}
	h = model.SshHost{
		Name: LocalHostDefaultName, Host: "127.0.0.1", Port: 22, Username: "root",
		AuthType: "local", Local: true, AgentStatus: "local", AgentVersion: "内置",
		Claimed: true, OnPanelHost: true,
	}
	if err := s.db.Create(&h).Error; err != nil {
		slog.Warn("本机伪主机初始化失败", "err", err)
	}
}

// IssueBootstrap 生成一次性引导 token（30 分钟），绑定到指定主机。
// 该 token 只用于首次回连换取长期 host token，泄露面比长期凭据小。
// 明文返回给调用方拼安装命令，落库的只有哈希：面板重启后命令仍在有效期内可用。
func (s *Service) IssueBootstrap(hostID uint) string {
	tok := randomHex(20)
	now := time.Now()
	exp := now.Add(30 * time.Minute)
	s.mu.Lock()
	for k, v := range s.boot {
		if now.After(v.expires) {
			delete(s.boot, k)
		}
	}
	s.boot[tok] = bootEntry{hostID: hostID, expires: exp}
	s.mu.Unlock()

	if s.db != nil {
		// 顺手清理过期行，避免这张表无限增长
		_ = s.db.Where("expires_at < ?", now).Delete(&model.AgentBootstrap{}).Error
		if err := s.db.Create(&model.AgentBootstrap{TokenHash: hashToken(tok), HostID: hostID, ExpiresAt: exp}).Error; err != nil {
			// 落库失败不影响本次安装：内存里仍然有效，只是面板重启后失效。
			slog.Warn("引导 token 落库失败", "host", hostID, "err", err)
		}
	}
	return tok
}

// ResolveToken 判定 token 属于引导还是长期凭据，返回主机 ID。
func (s *Service) ResolveToken(tok string) (hostID uint, bootstrap bool, ok bool) {
	if tok == "" {
		return 0, false, false
	}
	h := hashToken(tok)
	s.mu.Lock()
	if e, found := s.boot[tok]; found && time.Now().Before(e.expires) {
		s.mu.Unlock()
		return e.hostID, true, true
	}
	s.mu.Unlock()
	// 内存没有时查落库的引导 token：面板重启后用户手里的安装命令不能立刻失效。
	if s.db != nil {
		var b model.AgentBootstrap
		if err := s.db.Where("token_hash = ? AND expires_at > ?", h, time.Now()).First(&b).Error; err == nil {
			s.mu.Lock()
			s.boot[tok] = bootEntry{hostID: b.HostID, expires: b.ExpiresAt}
			s.mu.Unlock()
			return b.HostID, true, true
		}
		var host model.SshHost
		if err := s.db.Where("token_hash = ?", h).First(&host).Error; err != nil {
			return 0, false, false
		}
		return host.ID, false, true
	}
	return 0, false, false
}

// Online 主机当前是否有活跃连接。
// 除连接存在外还要求最近 45s 内有 hello/heartbeat（心跳 15s 一次）：TCP 半开时
// conn 仍在，但心跳已停，不能继续显示「在线」。
func (s *Service) Online(hostID uint) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.conns[hostID]; !ok {
		return false
	}
	if t, ok := s.alive[hostID]; ok && time.Since(t) > 45*time.Second {
		return false
	}
	return true
}

// RTT 主机 ↔ 面板控制面往返时间（微秒）。返回 0 表示没有测量/已过期。
//
// 只接受最近 45s 内的 pong：连接还在但网络半开时，旧值不能一直冒充实时延迟。
func (s *Service) RTT(hostID uint) int64 {
	s.mu.Lock()
	c := s.conns[hostID]
	s.mu.Unlock()
	if c == nil {
		return 0
	}
	at := c.rttAt.Load()
	if at == 0 || time.Since(time.Unix(0, at)) > 45*time.Second {
		return 0
	}
	return c.rttUs.Load()
}

// onPong 处理 tick 的即时回执，用面板侧发出的 seq 反算 RTT。
func (s *Service) onPong(c *conn, msg map[string]any) {
	raw, ok := msg["seq"].(string)
	if !ok {
		return
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq <= 0 {
		return
	}
	d := time.Since(time.Unix(0, seq))
	if d <= 0 || d > 60*time.Second {
		return
	}
	c.rttUs.Store(d.Microseconds())
	c.rttAt.Store(time.Now().UnixNano())
}

// LatestMetrics 最近一次指标。
func (s *Service) LatestMetrics(hostID uint) *Metrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.metrics[hostID]
}

// RecentEvents 最近事件（倒序）。
func (s *Service) RecentEvents(hostID uint, limit int) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.events[hostID]
	if limit <= 0 || limit > len(list) {
		limit = len(list)
	}
	out := make([]Event, 0, limit)
	for i := len(list) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, list[i])
	}
	return out
}

// Serve 处理一条 Agent 长连接（阻塞到断开）。bootstrap=true 时签发长期 token。
// 调用方需已完成 token 认证（如带 query token 的场景）。
func (s *Service) Serve(hostID uint, c *websocket.Conn, bootstrap bool, clientIP string) {
	s.serve(hostID, c, bootstrap, nil, clientIP)
}

// ServeAuth 接受尚未认证的连接：从首帧 hello 里取 token 完成认证再进入会话。
// 这样 token 不会出现在 URL/访问日志里，Agent 也只需在 hello 中携带凭据。
func (s *Service) ServeAuth(c *websocket.Conn, clientIP string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mt, data, err := c.Read(ctx)
	if err != nil || mt != websocket.MessageText {
		_ = c.Close(websocket.StatusPolicyViolation, "no hello")
		return
	}
	var msg map[string]any
	if json.Unmarshal(data, &msg) != nil || str(msg["type"]) != "hello" {
		_ = c.Close(websocket.StatusPolicyViolation, "bad hello")
		return
	}
	hostID, bootstrap, ok := s.ResolveToken(str(msg["token"]))
	if !ok {
		_ = c.Close(websocket.StatusPolicyViolation, "invalid token")
		return
	}
	s.serve(hostID, c, bootstrap, msg, clientIP)
}

func (s *Service) serve(hostID uint, c *websocket.Conn, bootstrap bool, first map[string]any, clientIP string) {
	defer c.Close(websocket.StatusNormalClosure, "")
	ac := &conn{c: c, done: make(chan struct{})}

	s.mu.Lock()
	if old, ok := s.conns[hostID]; ok {
		old.mu.Lock()
		_ = old.c.Close(websocket.StatusGoingAway, "replaced by new connection")
		old.mu.Unlock()
	}
	s.defenseReports.Delete(hostID)
	s.conns[hostID] = ac
	s.mu.Unlock()

	// 服务端定时下发 tick：Agent 侧读超时 30s，面板重启/网络半开时能在一个
	// tick 周期内发现断连并重连，而不是等应用层心跳 90s 超时才恢复。
	//
	// tick 带面板侧 seq，新 Agent 会立即回 pong；旧 Agent 忽略 seq，不影响兼容。
	// RTT 走控制面，只反映「主机 ↔ 面板」链路，转发弧线再用入口+目标两份估算。
	done := make(chan struct{})
	defer close(done)
	sendTick := func() bool {
		// seq 用字符串传：UnixNano 超过 float64 精度，往返会被 JSON 舍入。
		seq := strconv.FormatInt(time.Now().UnixNano(), 10)
		return ac.send(map[string]any{"type": "tick", "seq": seq}) == nil
	}
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if !sendTick() {
					return
				}
			}
		}
	}()

	defer func() {
		// 先让等待方（换绑）知道这条连接已不再处理消息，再清理连接级资源。
		close(ac.done)
		removed := false
		s.mu.Lock()
		if cur, ok := s.conns[hostID]; ok && cur == ac {
			delete(s.conns, hostID)
			removed = true
		}
		s.mu.Unlock()
		// 被新连接替换时旧 serve 也会走到这里，不能把新连接的状态标成离线；
		// 但旧连接上打开的 shell 已经随连接断开，必须逐个通知关闭。
		s.closeShellsForConn(ac, "Agent 连接断开")
		s.closeExecsForConn(ac, "Agent 连接断开")
		if removed {
			s.markOffline(hostID)
		}
	}()

	tokenToSend := ""
	if bootstrap {
		tokenToSend = randomHex(32)
		// 引导 token 不做「用一次即删」：安装脚本每次都会把它写进目标机 config，
		// 重复执行同一条安装命令（重装/修复 Agent）时若已失效，Agent 会拿着死
		// token 永久连不上。改为在 30 分钟有效期内可重复换取长期 token（幂等），
		// 过期由 IssueBootstrap/ResolveToken 的 expires_at 清理；卸载与删主机仍会显式清除。
		s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("token_hash", hashToken(tokenToSend))
	}

	// 认证阶段已经读过首帧 hello，直接用它完成上线登记并下发长期 token。
	if first != nil {
		s.onHello(hostID, ac, first, tokenToSend, clientIP)
		go s.flushQueued(hostID)
	}

	for {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		mt, data, err := c.Read(ctx)
		cancel()
		if err != nil {
			return
		}
		if mt != websocket.MessageText {
			continue
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch str(msg["type"]) {
		case "hello":
			s.onHello(hostID, ac, msg, tokenToSend, clientIP)
			go s.flushQueued(hostID)
		case "pong":
			s.onPong(ac, msg)
		case "heartbeat":
			s.onHeartbeat(hostID, msg)
		case "metrics":
			s.onHeartbeat(hostID, msg)
		case "event":
			s.onEvent(hostID, msg)
		case "defense_batch":
			if err := s.acceptDefenseBatch(hostID, msg); err == nil {
				_ = ac.send(map[string]any{"type": "defense_ack", "batch": str(msg["batch"])})
			} else {
				slog.Warn("主机防御事件入库失败", "host", hostID, "err", err)
			}
		case "cmdResult":
			s.onResult(hostID, msg)
		case "transfer":
			s.onTransfer(hostID, msg)
		case "shell_output":
			s.onShellOutput(hostID, msg)
		case "shell_exit":
			s.onShellExit(hostID, msg)
		case "exec_output":
			s.onExecOutput(hostID, msg)
		case "exec_exit":
			s.onExecExit(hostID, msg)
		case "tunnel_status":
			s.onTunnelStatus(hostID, msg)
		}
	}
}

// TunnelStatusHook 隧道状态回报的落库回调（由 boot 注入 mesh 服务）。
// 用回调而不是直接依赖 mesh 包：agent 是底层包，不能反向依赖控制面。
type TunnelStatusHook func(hostID uint, status, name, errMsg string, rx, tx uint64)

// SetTunnelStatusHook 注册隧道状态回调。
func (s *Service) SetTunnelStatusHook(fn TunnelStatusHook) {
	s.mu.Lock()
	s.tunnelStatus = fn
	s.mu.Unlock()
}

// onTunnelStatus Agent 上报隧道状态。
func (s *Service) onTunnelStatus(hostID uint, msg map[string]any) {
	s.mu.Lock()
	fn := s.tunnelStatus
	s.mu.Unlock()
	if fn == nil {
		return
	}
	var rx, tx uint64
	if v, ok := msg["rx"].(float64); ok {
		rx = uint64(v)
	}
	if v, ok := msg["tx"].(float64); ok {
		tx = uint64(v)
	}
	fn(hostID, str(msg["status"]), str(msg["name"]), str(msg["error"]), rx, tx)
}

func (s *Service) SetPortForwardSyncHook(fn func(uint)) {
	s.mu.Lock()
	s.portFwdSync = fn
	s.mu.Unlock()
}

func (s *Service) SetPortForwardRefreshHook(fn func() error) {
	s.mu.Lock()
	s.portFwdRefresh = fn
	s.mu.Unlock()
}

// SetAgentOnlineHook 注册 Agent 上线后的通用回调（组网补 IP / 规则对账）。
func (s *Service) SetAgentOnlineHook(fn func(uint)) {
	s.mu.Lock()
	s.agentOnline = fn
	s.mu.Unlock()
}

func (s *Service) refreshPortForwardAllows() error {
	s.mu.Lock()
	fn := s.portFwdRefresh
	s.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
}

// helloUpdates 根据 hello 帧生成主机记录更新字段（不写库，便于单测）。
func (s *Service) helloUpdates(hostID uint, msg map[string]any, clientIP string, now time.Time) map[string]any {
	version := str(msg["version"])
	proto := str(msg["proto"])
	name := str(msg["hostname"])
	goos := str(msg["os"])
	arch := str(msg["arch"])
	caps := strList(msg["caps"])
	upd := map[string]any{
		"agent_id": str(msg["agentId"]), "agent_status": "online", "agent_version": version,
		"agent_proto": proto, "agent_last_seen": &now, "os_arch": goos + "/" + arch,
	}
	if goos != "" {
		upd["os"] = goos
	}
	if ip := strings.TrimSpace(clientIP); ip != "" {
		upd["remote_ip"] = ip
	} else if ip := str(msg["remoteIp"]); ip != "" {
		upd["remote_ip"] = ip
	}
	// 只覆盖非空值：老版本 Agent 重连时不能把已存的新字段清空。
	setStr := func(col, val string) {
		if strings.TrimSpace(val) != "" {
			upd[col] = strings.TrimSpace(val)
		}
	}
	setStr("hostname", name)
	setStr("os_name", str(msg["osName"]))
	setStr("os_version", str(msg["osVersion"]))
	setStr("kernel", str(msg["kernel"]))
	setStr("device_model", str(msg["deviceModel"]))
	setStr("cpu_model", str(msg["cpuModel"]))
	if n := intVal(msg["cores"]); n > 0 {
		upd["cores"] = n
	}
	if len(caps) > 0 {
		upd["agent_caps"] = strings.Join(caps, ",")
	}
	// Agent 上报的本机地址：面板据此判定该主机是否与面板同网namespace。
	// 旧 Agent 不带该字段，不能把已存值清空（此时靠主机地址与人工覆盖）。
	if addrs := strList(msg["netAddrs"]); len(addrs) > 0 {
		upd["net_addrs"] = strings.Join(addrs, ",")
	}
	// 回连即认领：命令安装建的记录是 claimed=false，等的是「Agent 真的连上来」
	// 而不是人工点一下。原来只有 POST /:id/claim 会置真，前端又没有认领入口，
	// 导致 Linux/Windows/macOS 三平台命令安装后永远显示「待认领」。
	// 这里以 Agent 首次成功 hello 作为认领依据（已认证，token 绑定该主机）。
	upd["claimed"] = true
	if name != "" {
		var cur model.SshHost
		if err := s.db.First(&cur, hostID).Error; err == nil && (cur.Name == "" || cur.Name == "待认领主机") {
			upd["name"] = name
		}
	}
	return upd
}

func (s *Service) onHello(hostID uint, ac *conn, msg map[string]any, newToken, clientIP string) {
	version := str(msg["version"])
	proto := str(msg["proto"])
	goos := str(msg["os"])
	arch := str(msg["arch"])
	caps := strList(msg["caps"])
	if !ProtocolOK(proto) {
		_ = ac.send(map[string]any{"type": "error", "message": "协议版本不兼容，请升级 Agent"})
		return
	}
	now := time.Now()
	s.mu.Lock()
	s.alive[hostID] = now
	s.mu.Unlock()
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Updates(s.helloUpdates(hostID, msg, clientIP, now))
	// 主机可能刚上报了 netAddrs：重算「与面板同网络命名空间」派生列，
	// 让 AI 与前端立刻知道宿主机自纳管场景可以走内置浏览器 127.0.0.1。
	if err := panelself.MarkHost(s.db, panelself.Current(), hostID); err != nil {
		slog.Warn("重算主机面板标记失败", "host", hostID, "err", err)
	}
	// 上次升级的结果（Windows 由升级辅助进程写盘）随首个 hello 上报：
	// 成或败都进主机事件，失败时把具体原因摆给用户，而不是只显示「还是旧版本」。
	if ur, ok := msg["upgradeResult"].(map[string]any); ok && len(ur) > 0 {
		if urOK, _ := ur["ok"].(bool); urOK {
			ver := str(ur["target"])
			s.EmitEvent(hostID, Event{Kind: "upgrade", Severity: "info",
				DetailCode:   "agent.event.upgrade_ok",
				DetailParams: map[string]any{"version": ver},
				Detail:       i18n.L("agent.event.upgrade_ok", map[string]any{"version": ver})})
		} else {
			errText := str(ur["error"])
			s.EmitEvent(hostID, Event{Kind: "upgrade", Severity: "warn",
				DetailCode:   "agent.event.upgrade_failed",
				DetailParams: map[string]any{"error": errText},
				Detail:       i18n.L("agent.event.upgrade_failed", map[string]any{"error": errText})})
		}
	}

	welcome := map[string]any{
		"type": "welcome", "hostId": hostID, "proto": Proto,
		"defenseAck": supportsCaps(goos, caps, "defense_v2"),
		"token":      newToken, "version": version,
	}
	// 隧道期望状态随 welcome 下发：面板重启或 Agent 掉线重连后，
	// Agent 能自行恢复隧道，不必等用户再点一次开关。
	if supportsCaps(goos, caps, "tunnel") {
		var h model.SshHost
		if err := s.db.Select("mesh_ip", "tunnel_enabled").First(&h, hostID).Error; err == nil {
			welcome["tunnel"] = map[string]any{
				"enabled": h.TunnelEnabled,
				"meshIp":  h.MeshIP,
				"mtu":     tunnelMTU,
			}
		}
	} else {
		// 新建主机默认加入组网，但旧版 Agent 没有 tunnel 能力：落成明确的错误态，
		// 而不是停在「建立中」。用户看到提示升级 Agent 后会自动恢复。
		_ = s.db.Model(&model.SshHost{}).
			Where("id = ? AND tunnel_enabled = ?", hostID, true).
			Updates(map[string]any{
				"tunnel_status": "error",
				"tunnel_error":  "Agent 版本过旧，不支持组网隧道（请升级 Agent）",
			})
	}
	_ = ac.send(welcome)
	// 回连即检查：面板内置的 Agent 版本更新时立即自动升级（失败有冷却，不会刷屏重试）
	go s.maybeAutoUpgrade(hostID, version, goos, arch)
	// 回连即下发主动防御策略（仅具备能力的平台；老版本 Linux Agent 由 legacy 规则保留）
	if supportsCaps(goos, caps, "defense") {
		go s.PushDefensePolicy(hostID)
	}
	if supportsCaps(goos, caps, "portfwd") {
		s.mu.Lock()
		pfSync := s.portFwdSync
		onlineHook := s.agentOnline
		s.mu.Unlock()
		if pfSync != nil {
			go pfSync(hostID)
		}
		if onlineHook != nil {
			go onlineHook(hostID)
		}
	}
	slog.Info("Agent 上线", "host", hostID, "version", version, "os", goos+"/"+arch)
	s.emitSystem(hostID, "online", "info", str(msg["hostname"])+" "+version)
}

// supportsCaps 平台/能力位判断。旧版 Linux Agent 不上报 caps，按 legacy 能力
// 保留 defense/audit/firewall/portfwd，但不含 transfer/shell（需升级后才能用）。
func supportsCaps(goos string, caps []string, cap string) bool {
	if len(caps) > 0 {
		for _, c := range caps {
			if strings.TrimSpace(c) == cap {
				return true
			}
		}
		return false
	}
	// 旧库/旧 Agent 可能没有 os 字段；沿用「老 Linux」语义，但不含新协议能力。
	// exec 也属于新协议（exec_start 未被识别的 Agent 会静默忽略帧，任务就永远等不到结果），
	// 旧 Agent 必须由面板明确拒绝并提示升级。
	return (goos == "linux" || goos == "") && cap != "transfer" && cap != "shell" && cap != "browse" &&
		cap != "fsresolve" && cap != "fsread" && cap != "fsreadwin" && cap != "fswrite" && cap != "processes" &&
		cap != "exec" && cap != "defense_v2" && cap != "firewall_v2" && cap != "firewall_v3"
}

// Supports 主机当前是否具备某能力（读 DB，供面板路由/定时任务预检）。
func (s *Service) Supports(hostID uint, cap string) bool {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return false
	}
	goos := h.OS
	if goos == "" && strings.Contains(h.OSArch, "/") {
		goos = strings.SplitN(h.OSArch, "/", 2)[0]
	}
	var caps []string
	if h.AgentCaps != "" {
		caps = strings.Split(h.AgentCaps, ",")
	}
	return supportsCaps(goos, caps, cap)
}

func (s *Service) onHeartbeat(hostID uint, msg map[string]any) {
	now := time.Now()
	s.mu.Lock()
	s.alive[hostID] = now
	s.mu.Unlock()
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Updates(map[string]any{"agent_status": "online", "agent_last_seen": &now})

	if health, ok := msg["defense"]; ok {
		s.receiveDefenseHealth(hostID, health)
	}
	raw, _ := json.Marshal(msg["metrics"])
	var m Metrics
	if len(raw) > 0 && json.Unmarshal(raw, &m) == nil {
		m.T = now
		s.mu.Lock()
		s.metrics[hostID] = &m
		s.mu.Unlock()
		s.recordMetricsSample(hostID, &m)
	}
}

func (s *Service) onEvent(hostID uint, msg map[string]any) {
	raw, _ := json.Marshal(msg["event"])
	var e Event
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	// 老 Agent 用 warning 表示 warn；统一成前端识别的事件级别。
	if e.Severity == "warning" {
		e.Severity = "warn"
	}
	s.EmitEvent(hostID, e)
}

// EmitEvent 写入主机事件环、广播 host-event，并把安全/端口转发事件发布到总线。
// 本机端口转发运行期事件也经此进入事件 Tab，避免只发总线、页面看不到。
func (s *Service) EmitEvent(hostID uint, e Event) {
	e.HostID = hostID
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	s.mu.Lock()
	s.evSeq++
	if e.ID == 0 {
		e.ID = s.evSeq
	}
	ring := append(s.events[hostID], e)
	if len(ring) > 200 {
		ring = ring[len(ring)-200:]
	}
	s.events[hostID] = ring
	s.mu.Unlock()
	// 复用面板 WS 主题，前端一台机器也能实时看到事件
	if b, err := json.Marshal(e); err == nil {
		s.hub.Broadcast("host-event", b)
	}
	// 安全类事件进事件总线：AI 运维（opsagent）订阅 host.security 自动分析处置
	if securityEventKinds[e.Kind] && s.bus != nil {
		s.bus.Publish("host.security", map[string]any{
			"hostId":       e.HostID,
			"kind":         e.Kind,
			"severity":     e.Severity,
			"ip":           e.IP,
			"user":         e.User,
			"count":        e.Count,
			"action":       e.Action,
			"detail":       e.Detail,
			"detailCode":   e.DetailCode,
			"detailParams": e.DetailParams,
			"evidence":     e.Evidence, "path": e.Path, "process": e.Process, "method": e.Method,
			"time": e.Time.Format(time.RFC3339),
		})
	}
	// 端口转发运行期事件（目标不可达、会话超限等）同样进入总线，供 AI/Webhook 订阅。
	if strings.HasPrefix(e.Kind, "portfwd.") && s.bus != nil {
		s.bus.Publish(e.Kind, map[string]any{
			"hostId": e.HostID, "kind": e.Kind, "detail": e.Detail,
			"detailCode": e.DetailCode, "detailParams": e.DetailParams,
			"evidence": e.Evidence, "path": e.Path, "process": e.Process, "method": e.Method,
			"mappingId": e.MappingID,
			"severity":  e.Severity, "time": e.Time.Format(time.RFC3339),
		})
	}
}

func (s *Service) onResult(hostID uint, msg map[string]any) {
	id := str(msg["id"])
	kind := str(msg["kind"])
	res := result{OK: boolOf(msg["ok"]), Output: str(msg["output"]), Error: str(msg["error"])}
	// 静默指令（fs_list 等高频只读浏览）没有落库行，跳过写入与事件
	if !quietKinds[kind] {
		now := time.Now()
		status := "ok"
		if !res.OK {
			status = "failed"
		}
		_ = s.db.Model(&model.AgentCommand{}).Where("id = ?", id).
			Updates(map[string]any{"status": status, "output": res.Output, "error": res.Error, "acked_at": &now})
		// 指令结果也进事件流：卸载/加固这类动作必须留痕
		s.emitSystemEvent(hostID, Event{
			Kind: "command_done", KindParams: map[string]any{"kind": kind},
			Severity: "info", Detail: firstLine(res.Output + res.Error),
		})
	}

	s.mu.Lock()
	ch := s.waiters[id]
	delete(s.waiters, id)
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- res:
		default:
		}
	}
}

// Exec 下发指令并等待 ack。主机离线时指令留在队列，连上后自动补发。
// quietKinds 里的高频只读指令不落 agent_commands、不写事件流。
func (s *Service) Exec(hostID uint, kind string, params map[string]any, timeout time.Duration) (*result, error) {
	quiet := quietKinds[kind]
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	id := randomHex(16)
	if !quiet {
		pb, _ := json.Marshal(params)
		cmd := model.AgentCommand{ID: id, HostID: hostID, Kind: kind, Params: string(pb), Status: "queued", CreatedAt: time.Now()}
		if err := s.db.Create(&cmd).Error; err != nil {
			return nil, err
		}
	}
	ch := make(chan result, 1)
	s.mu.Lock()
	s.waiters[id] = ch
	ac, online := s.conns[hostID]
	s.mu.Unlock()

	if online {
		if err := ac.send(map[string]any{"type": "cmd", "id": id, "kind": kind, "params": params}); err != nil {
			slog.Warn("指令发送失败，留待重连补发", "host", hostID, "err", err)
		} else if !quiet {
			_ = s.db.Model(&model.AgentCommand{}).Where("id = ?", id).Update("status", "sent")
		}
	}

	select {
	case res := <-ch:
		return &res, nil
	case <-time.After(timeout):
		s.mu.Lock()
		delete(s.waiters, id)
		s.mu.Unlock()
		if !quiet {
			_ = s.db.Model(&model.AgentCommand{}).Where("id = ?", id).Update("status", "timeout")
		}
		return nil, fmt.Errorf("等待 Agent 响应超时（%s）", timeout)
	}
}

// flushQueued 主机连上后补发排队指令。
func (s *Service) flushQueued(hostID uint) {
	var cmds []model.AgentCommand
	_ = s.db.Where("host_id = ? AND status = ?", hostID, "queued").Order("created_at").Limit(20).Find(&cmds).Error
	for _, cmd := range cmds {
		s.mu.Lock()
		ac, ok := s.conns[hostID]
		s.mu.Unlock()
		if !ok {
			return
		}
		var params map[string]any
		_ = json.Unmarshal([]byte(cmd.Params), &params)
		if err := ac.send(map[string]any{"type": "cmd", "id": cmd.ID, "kind": cmd.Kind, "params": params}); err == nil {
			_ = s.db.Model(&model.AgentCommand{}).Where("id = ?", cmd.ID).Update("status", "sent")
		}
	}
}

func (s *Service) markOffline(hostID uint) {
	s.mu.Lock()
	delete(s.alive, hostID)
	s.mu.Unlock()
	// 不改 agent_last_seen：保留最后一次真实心跳时间，前端显示「最后在线」才有意义
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Update("agent_status", "offline")
	slog.Info("Agent 下线", "host", hostID)
	s.emitSystemEvent(hostID, Event{
		Kind: "offline", Severity: "warn",
		DetailCode: "agent.event.detail.offline",
		Detail:     i18n.L("agent.event.detail.offline", nil),
	})
}

// emitSystem 快速写一条只有兜底文本的系统事件（Kind 使用稳定 code，REST 出口本地化）。
func (s *Service) emitSystem(hostID uint, kind, severity, detail string) {
	s.emitSystemEvent(hostID, Event{Kind: kind, Severity: severity, Detail: detail})
}

// emitSystemEvent 写系统事件（kind/detail 可带展示 code 与参数），广播 host-event。
func (s *Service) emitSystemEvent(hostID uint, e Event) {
	e.HostID = hostID
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	s.mu.Lock()
	s.evSeq++
	if e.ID == 0 {
		e.ID = s.evSeq
	}
	ring := append(s.events[hostID], e)
	if len(ring) > 200 {
		ring = ring[len(ring)-200:]
	}
	s.events[hostID] = ring
	s.mu.Unlock()
	if b, err := json.Marshal(e); err == nil {
		s.hub.Broadcast("host-event", b)
	}
}

// MarkUninstalled 面板下发卸载并确认成功：只改状态，记录由用户显式删除。
func (s *Service) MarkUninstalled(hostID uint) {
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Updates(map[string]any{"agent_status": "uninstalled", "agent_id": "", "token_hash": ""})
	// 卸载后残留的引导 token 不应还能换到新凭据。
	_ = s.db.Where("host_id = ?", hostID).Delete(&model.AgentBootstrap{}).Error
	s.mu.Lock()
	for k, v := range s.boot {
		if v.hostID == hostID {
			delete(s.boot, k)
		}
	}
	s.mu.Unlock()
}

// ResetBinding 让一条主机记录改由另一台机器接管。
//
// 只作废旧机器绑定的凭据并断开在线连接；名称/分组/组网地址/隧道开关/端口转发/
// 防火墙策略等「管理态」不动，机器相关字段由调用方清空。
func (s *Service) ResetBinding(hostID uint) {
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("token_hash", "").Error
	// 旧机器的引导 token 不能继续换取新凭据。
	_ = s.db.Where("host_id = ?", hostID).Delete(&model.AgentBootstrap{}).Error
	s.mu.Lock()
	for k, v := range s.boot {
		if v.hostID == hostID {
			delete(s.boot, k)
		}
	}
	old := s.conns[hostID]
	// 先摘连接记录再关闭：serve 的 defer 只在「自己仍是当前连接」时标离线，
	// 这里由调用方统一把状态置为 pending（等待新机器回连）。
	delete(s.conns, hostID)
	delete(s.alive, hostID)
	delete(s.metrics, hostID)
	s.defenseReports.Delete(hostID)
	s.mu.Unlock()
	if old != nil {
		old.mu.Lock()
		// 不做优雅关闭：旧机器可能已经卸载/断电，等对端回 close 帧会白等几秒。
		// 直接断 TCP 足够——旧凭据已作废，它即使重连也过不了认证。
		_ = old.c.CloseNow()
		old.mu.Unlock()
		// 等旧连接退出读循环：否则它手里刚读到的心跳/hello 可能在调用方清空
		// Agent 字段之后又把状态写回 online，留下「已换绑但显示在线」的假象。
		select {
		case <-old.done:
		case <-time.After(5 * time.Second):
		}
	}
}

// Claim 认领命令安装的主机（补名字）。
func (s *Service) Claim(hostID uint, name string) error {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return fmt.Errorf("主机不存在")
	}
	if name == "" {
		name = h.Host
	}
	return s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Updates(map[string]any{"claimed": true, "name": name}).Error
}

// SetVersion 升级完成后回写版本（Agent 会在重连 hello 时再覆盖一次）。
func (s *Service) SetVersion(hostID uint, version string) {
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).Update("agent_version", version)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// str/boolOf 宽松取值，避免 Agent 侧 JSON 类型差异导致 panic。
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func boolOf(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

// strList 兼容 JSON 数组/逗号分隔字符串；Agent 上报 caps 用数组。
func strList(v any) []string {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		var out []string
		for _, s := range strings.Split(x, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func intVal(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n := 0
		for _, c := range x {
			if c < '0' || c > '9' {
				return 0
			}
			n = n*10 + int(c-'0')
		}
		return n
	}
	return 0
}

func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' || r == '\r' {
			return s[:i]
		}
	}
	return s
}
