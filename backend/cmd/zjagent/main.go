// zjagent 主机 Agent：单静态二进制，子命令 install/run/uninstall/version/doctor/update。
//
// 设计边界：
//   - 只提供结构化动作（采集、审计、卸载、升级）与受控交互终端（shell_*，仅面板认证连接可用），
//     不提供任意命令的通用 exec 接口；
//   - 出站连接面板，不在目标机开放入站端口；
//   - 断线时事件进本地 spool，恢复后补传；指令按 ID 去重，重复下发回放上次结果。
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/portforward"
)

type config struct {
	Panel            string   `json:"panel"`
	Token            string   `json:"token"`
	Version          string   `json:"version"`
	Log              string   `json:"log,omitempty"`
	StateDir         string   `json:"stateDir,omitempty"`
	FileRoots        []string `json:"fileRoots,omitempty"`
	MaxTransferBytes int64    `json:"maxTransferBytes,omitempty"`
}

type cmdMsg struct {
	Type   string         `json:"type"`
	ID     string         `json:"id"`
	Kind   string         `json:"kind"`
	Params map[string]any `json:"params"`
}

type client struct {
	cfg     config
	conn    *websocket.Conn
	writeMu sync.Mutex
	seenMu  sync.Mutex
	seen    map[string]string // cmdID -> 上次结果（去重）
	host    string
	agentID string
	rootCtx context.Context

	transferMu sync.Mutex
	sources    map[string]context.CancelFunc
	sinks      map[string]*transferSinkSession
	fsStreams  map[string]context.CancelFunc

	// 交互式终端：一个 Agent 可同时承载少量 shell 会话。
	shellMu sync.Mutex
	shells  map[string]*agentShellSession

	// 非交互命令执行（host_exec 的 Agent 通道）：一次 exec_start 一条命令。
	execMu sync.Mutex
	execs  map[string]*agentExecSession
}

// activeClient 当前活跃的控制连接，供没有 client 引用的辅助 goroutine
// （隧道状态上报）发消息。单连接模型下只需要一个指针。
var (
	activeClientMu sync.RWMutex
	activeClient   *client
)

func setActiveClient(c *client) {
	activeClientMu.Lock()
	activeClient = c
	activeClientMu.Unlock()
}

func main() {
	if len(os.Args) < 2 {
		usage()
		return
	}
	initPathsFromArgs(os.Args[2:])
	openLog()
	switch os.Args[1] {
	case "run":
		runAgent(os.Args[2:])
	case "install":
		fmt.Println("请使用面板生成的安装脚本：Linux/macOS 用 install.sh，Windows 用 install.ps1")
	case "uninstall":
		purge := hasFlag(os.Args[2:], "--purge")
		startUninstall(purge)
		fmt.Println("已开始卸载，服务即将停止")
	case "version":
		fmt.Printf("zjagent %s (proto %s, %s/%s)\n", buildinfo.Version, agentproto.Proto, runtime.GOOS, runtime.GOARCH)
	case "doctor":
		doctor()
	case "audit":
		if !hasCap("audit") {
			fmt.Println("当前系统不支持主机基线审计（仅 Linux）")
			return
		}
		auditCLI()
	case "firewall":
		if !hasCap("firewall") {
			fmt.Println("当前系统不支持主机防火墙托管（仅 Linux）")
			return
		}
		firewallCLI()
	case "update":
		fmt.Println("请由面板下发升级指令（主机页 → 升级），或重新执行安装脚本")
	case "upgrade-helper":
		// Windows 内部子命令：升级时由 Agent 派生，完成停服/替换/改 binPath/启动。
		runUpgradeHelper(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Println("用法: zjagent <run|install|uninstall|version|doctor|audit|firewall|upgrade-helper>")
	fmt.Println("  run            [--config 文件] [--state-dir 目录] [--log 文件] [--service] 运行（systemd/launchd/Windows 服务调用）")
	fmt.Println("  uninstall      [--purge] [--config 文件] 卸载（--purge 同时清理状态目录）")
	fmt.Println("  audit          <ssh|accounts|persistence|exposure|webshell|firewall> 本地只读检查，输出 JSON（仅 Linux）")
	fmt.Println("  firewall       <status|panic> 查看/应急清空面板托管防火墙（仅 Linux）")
	fmt.Println("  upgrade-helper 内部使用：Windows 升级时完成停服与二进制替换")
}

// auditCLI 让运维可在目标机直接跑只读检查（与面板下发同一套实现）。
func auditCLI() {
	if len(os.Args) < 3 {
		fmt.Println("用法: zjagent audit <ssh|accounts|persistence|exposure|webshell|firewall>")
		return
	}
	cmds := map[string]string{
		"ssh": "ssh_audit", "accounts": "accounts_audit", "persistence": "persistence_audit",
		"exposure": "exposure_audit", "webshell": "webshell_audit", "firewall": "firewall_status",
	}
	cmd, ok := cmds[os.Args[2]]
	if !ok {
		fmt.Println("未知检查类型: " + os.Args[2])
		os.Exit(1)
	}
	c := &client{}
	ok2, out := c.exec(cmd, nil)
	if !ok2 {
		fmt.Println(out)
		os.Exit(1)
	}
	fmt.Println(out)
}

func hasFlag(args []string, f string) bool {
	for _, a := range args {
		if a == f {
			return true
		}
	}
	return false
}

func loadConfig() config {
	var c config
	b, err := os.ReadFile(confPath)
	if err == nil {
		_ = json.Unmarshal(b, &c)
	}
	// 环境变量优先，便于容器/调试场景
	if v := os.Getenv("ZJAGENT_PANEL"); v != "" {
		c.Panel = v
	}
	if v := os.Getenv("ZJAGENT_TOKEN"); v != "" {
		c.Token = v
	}
	if c.Version == "" {
		c.Version = buildinfo.Version
	}
	return c
}

func saveConfig(c config) {
	_ = os.MkdirAll(filepath.Dir(confPath), 0o755)
	b, _ := json.Marshal(c)
	_ = os.WriteFile(confPath, b, 0o600)
}

func runAgent(args []string) {
	cfg := loadConfig()
	// 配置文件里也可声明 log/stateDir；命令行显式参数优先。
	if cfg.StateDir != "" {
		initPaths(confPath, cfg.StateDir, logPath)
	}
	if cfg.Log != "" && cfg.Log != logPath {
		logPath = cfg.Log
		openLog()
	}
	if cfg.Panel == "" {
		fmt.Fprintln(os.Stderr, "缺少面板地址：请检查 "+confPath)
		os.Exit(1)
	}
	_ = os.MkdirAll(stateDir, 0o755)
	// 上次升级遗留的暂存二进制（Windows 辅助进程运行的 exe 删不掉，只能这里清）。
	cleanupUpgradeStage()

	// Linux 才恢复内核防火墙与主动防御；端口转发是用户态转发，Windows 也支持。
	if runtime.GOOS == "linux" {
		// 先恢复本机已确认的防火墙规则，再连面板：面板宕机 + 主机重启时不能裸奔。
		restoreFirewallOnBoot()
	}
	if hasCap("portfwd") {
		// 端口映射不能随 Agent 进程重启一起消失。
		restorePortForwardsOnBoot()
	}
	if hasCap("relay") {
		// 跨主机转发的上游拨号走面板中继；本机规则仍直连（dialer 内部按 spec.Relay 分流）。
		relayRT.setConfig(relayAgentConfig(cfg.Panel, cfg.Token))
		portForwardManager().SetDialer(relayDialer{})
	}

	c := &client{cfg: cfg, seen: map[string]string{}}
	c.host, _ = os.Hostname()
	c.agentID = readOrCreateID()
	setActiveClient(c)
	if hasCap("portfwd") {
		// 端口转发运行期事件走现有 event 通道，面板会写入主机事件流并发布 portfwd.* 总线事件。
		setPortForwardEventReporter(func(ev portforward.Event) {
			go func() {
				_ = c.send(map[string]any{
					"type": "event",
					"event": map[string]any{
						"kind": ev.Kind, "severity": "warning", "detail": ev.Detail,
						"mappingId": ev.MappingID, "time": time.Now().Format(time.RFC3339),
					},
				})
			}()
		})
	}

	runLoop := func(ctx context.Context) {
		c.rootCtx = ctx
		if hasCap("defense") {
			// 主动防御：常驻攻击检测（SSH 爆破等），策略在面板、检测在本机。
			go startDefense(ctx, c)
		}
		c.loop(ctx)
	}

	if hasFlag(args, "--service") {
		if runServiceLoop(runLoop) {
			return
		}
		logf("未由服务管理器拉起（或当前平台不支持 --service），回退控制台模式")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	runLoop(ctx)
}

func readOrCreateID() string {
	p := stateDir + "/agent.id"
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	_ = os.WriteFile(p, []byte(id), 0o600)
	return id
}

// loop 建立连接 → 握手 → 收发；断开按退避重连，永不退出（交给 systemd 兜底）。
func (c *client) loop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := c.connect(ctx)
		if err != nil {
			logf("连接失败: %v（%s 后重试）", err, backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (c *client) connect(ctx context.Context) error {
	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	defer dialCancel()
	url := wsURL(c.cfg.Panel)
	conn, _, err := websocket.Dial(dialCtx, url, &websocket.DialOptions{HTTPClient: panelHTTPClient()})
	if err != nil {
		return err
	}
	// fs_read 的文件内容走控制 WS 回传，默认 32KB 读取上限会把正文截断/拒绝。
	conn.SetReadLimit(16 << 20)
	if c.conn != nil {
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
	}
	// 单条连接的生命周期：Read 退出后必须取消心跳 goroutine，否则 connect 会
	// 卡在 <-done 上永不返回，断线后 Agent 也就永远不会重连。
	connCtx, cancel := context.WithCancel(ctx)
	c.conn = conn
	defer func() {
		cancel()
		// 连接断开后 shell 已无人消费输出：立即结束本地进程，避免留下孤儿终端。
		c.closeAllShells()
		// 命令同理：输出无人接收，继续跑只会在主机上留下管不到的进程。
		c.closeAllExecs()
		_ = conn.Close(websocket.StatusNormalClosure, "")
		c.conn = nil
	}()

	skew := int64(0)
	if t, err := httpGetInt(c.cfg.Panel); err == nil {
		skew = t
	}
	hi := collectHostInfo()
	hello := map[string]any{
		"type": "hello", "token": c.cfg.Token, "agentId": c.agentID,
		"version": buildinfo.Version, "proto": agentproto.Proto,
		"os": runtime.GOOS, "arch": runtime.GOARCH, "hostname": hi.Hostname,
		"osName": hi.OSName, "osVersion": hi.OSVersion, "kernel": hi.Kernel,
		"deviceModel": hi.DeviceModel, "cpuModel": hi.CPUModel, "cores": hi.Cores,
		// netAddrs 用于面板判定「这台主机是否与面板同网络命名空间」：
		// 宿主机自纳管时浏览器可直接用 127.0.0.1 访问其服务。
		"netAddrs":    hi.NetAddrs,
		"caps":        agentCaps(),
		"clockSkewMs": skew,
	}
	// 上次升级的结果（Windows 辅助进程写盘）随首次 hello 上报，面板据此判断
	// 「升级到底成没成」，不再只凭一句「即将重启」。
	if ur := takeUpgradeResult(); ur != nil {
		hello["upgradeResult"] = ur
	}
	c.send(hello)
	logf("已连接 %s", url)

	// 心跳与指标：15s 一次
	done := make(chan struct{})
	go func() {
		defer close(done)
		tk := time.NewTicker(15 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-tk.C:
				m := collect()
				c.send(map[string]any{"type": "heartbeat", "metrics": m})
			}
		}
	}()
	defer func() { cancel(); <-done }()

	// 补传断网期间的事件
	c.flushSpool()

	for {
		// 服务端每 10s 下发 tick；30s 没收到任何数据说明连接已死，快速重连。
		readCtx, rc := context.WithTimeout(connCtx, 30*time.Second)
		mt, data, err := conn.Read(readCtx)
		rc()
		if err != nil {
			return err
		}
		if mt != websocket.MessageText {
			continue
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch s(msg["type"]) {
		case "tick":
			// 面板 tick 带 seq 时立即回 pong，用于控制面 RTT；旧面板不带 seq 时忽略。
			if seq, ok := msg["seq"]; ok {
				_ = c.send(map[string]any{"type": "pong", "seq": seq})
			}
		case "welcome":
			if tok := s(msg["token"]); tok != "" && tok != c.cfg.Token {
				c.cfg.Token = tok
				saveConfig(c.cfg)
				logf("已换取长期 token")
			}
			// 中继需要入口主机 ID 才能声明转发规则，由面板 welcome 下发。
			if id := num(msg["hostId"]); id > 0 {
				relayRT.setHostID(uint(id))
				relayRT.setConfig(relayAgentConfig(c.cfg.Panel, c.cfg.Token))
			}
			// 隧道只需要面板地址与 token；主机身份由面板按 token 反查。
			tunnelRT.setConfig(tunnelAgentConfig(c.cfg.Panel, c.cfg.Token))
			// 隧道期望状态随 welcome 下发：面板重启/Agent 重连后自动恢复，
			// 不必再等一条 tunnel_apply（否则面板重启会让隧道永久断开）。
			// 期望「关」时也要收敛：备份恢复等场景可能把开关回滚成关，
			// 只处理「开」会让 Agent 留着一条永远被面板拒绝的隧道反复重连。
			if hasCap("tunnel") {
				if enabled, meshIP, mtu, ok := tunnelConfigFromWelcome(msg); ok {
					go tunnelRT.Apply(enabled, meshIP, mtu)
				}
			}
		case "cmd":
			var cm cmdMsg
			_ = json.Unmarshal(data, &cm)
			go c.handleCmd(cm)
		case "shell_open":
			c.shellOpen(msg)
		case "shell_input":
			c.shellInput(msg)
		case "shell_resize":
			c.shellResize(msg)
		case "shell_close":
			c.shellClose(msg)
		case "exec_start":
			c.execStart(msg)
		case "exec_cancel":
			c.execCancel(msg)
		}
	}
}

func (c *client) send(v any) error {
	b, _ := json.Marshal(v)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if c.conn == nil {
		return fmt.Errorf("未连接")
	}
	return c.conn.Write(ctx, websocket.MessageText, b)
}

// handleCmd 指令串行处理（单机动作互斥，避免两把锁同时改 sshd 配置）。
func (c *client) handleCmd(cm cmdMsg) {
	c.seenMu.Lock()
	if prev, ok := c.seen[cm.ID]; ok {
		c.seenMu.Unlock()
		_ = c.send(map[string]any{"type": "cmdResult", "id": cm.ID, "kind": cm.Kind, "ok": true, "output": prev})
		return
	}
	c.seenMu.Unlock()

	ok, out := c.exec(cm.Kind, cm.Params)

	// 大结果（fs_read 的文件内容）不进去重缓存：500 条 × 8MB 会把 Agent 内存打满。
	// 丢弃缓存只会让极少数重发指令重新执行一次，不影响正确性。
	c.seenMu.Lock()
	if len(out) <= 64<<10 {
		if len(c.seen) > 500 { // 防无限增长：清空重建即可，重复指令会重新执行一次
			c.seen = map[string]string{}
		}
		c.seen[cm.ID] = out
	}
	c.seenMu.Unlock()

	_ = c.send(map[string]any{"type": "cmdResult", "id": cm.ID, "kind": cm.Kind, "ok": ok, "output": out})
}

func (c *client) exec(kind string, p map[string]any) (bool, string) {
	if ok, msg := unsupportedKind(kind); ok {
		return false, msg
	}
	switch kind {
	case "ping":
		return true, "pong"
	case "metrics":
		b, _ := json.Marshal(collect())
		return true, string(b)
	case "processes":
		return processesCmd(p)
	case "list_ports":
		b, _ := json.Marshal(collectPorts())
		return true, string(b)
	case "ssh_audit":
		return sshAudit()
	case "accounts_audit":
		return accountsAudit()
	case "persistence_audit":
		return persistenceAudit()
	case "exposure_audit":
		return exposureAudit()
	case "webshell_audit":
		return webshellAudit()
	case "firewall_status", "fw.status":
		return firewallStatus()
	case "firewall_apply", "fw.apply":
		return firewallApplyCmd(p)
	case "firewall_confirm", "fw.confirm":
		return firewallConfirmCmd(p)
	case "firewall_rollback", "fw.rollback":
		return firewallRollbackCmd(p)
	case "firewall_takeover", "fw.takeover":
		return firewallTakeoverCmd(p)
	case "firewall_panic", "fw.panic":
		return firewallPanicCmd(p)
	case "portfwd_apply":
		return portfwdApplyCmd(p)
	case "portfwd_status":
		return portfwdStatusCmd(p)
	case "relay_accept":
		return relayAcceptCmd(p)
	case "tunnel_apply":
		return tunnelApplyCmd(p)
	case "ban_ip":
		return banIP(p)
	case "unban_ip":
		return unbanIP(p)
	case "defense_policy":
		return defensePolicyCmd(p)
	case "uninstall":
		// 先回 ack，再由脱离会话的子进程完成卸载（当前进程会被服务管理器杀掉）
		startUninstall(true)
		return true, "已开始卸载，服务将停止"
	case "upgrade":
		return c.upgrade(p)
	case "fs_list":
		return c.fsListCmd(p)
	case "fs_read":
		return c.fsReadCmd(p)
	case "fs_write":
		return c.fsWriteCmd(p)
	case "fs_manage":
		return c.fsManageCmd(p)
	case "fs_stream":
		return c.fsStreamCmd(p)
	case "transfer_source":
		return c.transferSourceCmd(p)
	case "transfer_sink":
		return c.transferSinkCmd(p)
	case "transfer_commit":
		return c.transferCommitCmd(p)
	case "transfer_abort":
		return c.transferAbortCmd(p)
	default:
		return false, "未知指令: " + kind
	}
}

// upgrade 下载 → 校验 → 落到 versions/<v> → 切 symlink（Windows 改 SCM binPath）→ 重启。
// 失败不切换，旧版本继续跑；Windows 运行中的 exe 不原地覆盖。
func (c *client) upgrade(p map[string]any) (bool, string) {
	path, _ := p["path"].(string)
	url, _ := p["url"].(string)
	sum, _ := p["sha256"].(string)
	ver, _ := p["version"].(string)
	if url == "" && path != "" {
		url = strings.TrimRight(c.cfg.Panel, "/") + path + "?token=" + c.cfg.Token
	}
	if url == "" || ver == "" {
		return false, "缺少 url/version"
	}
	if !validVersion(ver) {
		return false, "版本号非法: " + ver
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return false, err.Error()
	}
	tmp, err := os.CreateTemp(stateDir, "zjagent-upgrade-*")
	if err != nil {
		return false, err.Error()
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpName)
	if err := download(url, tmpName); err != nil {
		return false, "下载失败: " + err.Error()
	}
	if sum != "" {
		if got := fileSum(tmpName); got != sum {
			return false, "校验失败：期望 " + sum + "，实际 " + got
		}
	}

	dst := versionDir(ver)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err.Error()
	}
	if runtime.GOOS == "windows" {
		// Windows 不能覆盖运行中的 exe：新二进制先落到状态目录的暂存区，
		// 再由它自己的 upgrade-helper 子命令完成「停服 → 替换 → 改 binPath → 启动」。
		stageDir := filepath.Join(stateDir, "upgrade")
		if err := os.MkdirAll(stageDir, 0o700); err != nil {
			return false, err.Error()
		}
		staged := filepath.Join(stageDir, filepath.Base(dst))
		_ = os.Remove(staged)
		if err := os.Rename(tmpName, staged); err != nil {
			if err := copyFile(tmpName, staged); err != nil {
				return false, err.Error()
			}
		}
		if err := startUpgradeHelper(staged, dst, confPath, "zjagent"); err != nil {
			// 进程创建失败（极端环境）才退回 PowerShell；失败必须显式上报，
			// 不能再像旧实现那样吞掉启动错误还回「即将重启」。
			logf("派生升级辅助进程失败（%v），退回 PowerShell 方案", err)
			newPath := dst + ".new"
			_ = os.Remove(newPath)
			if err := copyFile(staged, newPath); err != nil {
				return false, "准备升级文件失败: " + err.Error()
			}
			if err := scheduleWindowsUpgrade(newPath, dst); err != nil {
				return false, "启动升级辅助失败: " + err.Error()
			}
		}
		return true, "已切换到 " + ver + "，即将重启"
	}

	_ = os.Remove(dst)
	if err := os.Rename(tmpName, dst); err != nil {
		if err := copyFile(tmpName, dst); err != nil {
			return false, err.Error()
		}
	}
	_ = os.Chmod(dst, 0o755)

	link := installBinPath()
	_ = os.MkdirAll(filepath.Dir(link), 0o755)
	_ = os.Remove(link)
	if err := os.Symlink(dst, link); err != nil {
		// 某些文件系统不支持 symlink：退化为直接复制到固定路径。
		if err := copyFile(dst, link); err != nil {
			return false, "切换二进制失败: " + err.Error()
		}
		_ = os.Chmod(link, 0o755)
	}
	scheduleServiceRestart(dst)
	return true, "已切换到 " + ver + "，即将重启"
}

func download(url, dst string) error {
	resp, err := panelHTTPClient().Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func fileSum(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

// ---- SSH 基线审计（只读） ----

type finding struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Risk   string `json:"risk"` // ok | warn | critical
	Advice string `json:"advice"`
}

func sshAudit() (bool, string) {
	findings := []finding{}
	path := "/etc/ssh/sshd_config"
	b, err := os.ReadFile(path)
	if err != nil {
		return false, "读取 sshd_config 失败: " + err.Error()
	}
	kv := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 {
			kv[strings.ToLower(f[0])] = strings.ToLower(f[1])
		}
	}
	get := func(k, def string) string {
		if v, ok := kv[k]; ok {
			return v
		}
		return def
	}
	add := func(k, v, risk, advice string) {
		findings = append(findings, finding{Key: k, Value: v, Risk: risk, Advice: advice})
	}

	permitRoot := get("permitrootlogin", "prohibit-password")
	if permitRoot == "yes" {
		add("PermitRootLogin", permitRoot, "critical", "禁止 root 直接登录：PermitRootLogin no")
	} else {
		add("PermitRootLogin", permitRoot, "ok", "")
	}
	pwd := get("passwordauthentication", "yes")
	if pwd == "yes" {
		add("PasswordAuthentication", pwd, "warn", "建议改为密钥登录，关闭密码登录")
	} else {
		add("PasswordAuthentication", pwd, "ok", "")
	}
	maxAuth := get("maxauthtries", "6")
	if n, _ := strconv.Atoi(maxAuth); n > 4 {
		add("MaxAuthTries", maxAuth, "warn", "建议不超过 4")
	} else {
		add("MaxAuthTries", maxAuth, "ok", "")
	}
	port := get("port", "22")
	add("Port", port, "ok", "非默认端口可减少扫描噪音（可选）")
	empty := get("permitemptypasswords", "no")
	if empty == "yes" {
		add("PermitEmptyPasswords", empty, "critical", "立即关闭空密码登录")
	} else {
		add("PermitEmptyPasswords", empty, "ok", "")
	}
	proto := get("protocol", "2")
	if proto != "2" {
		add("Protocol", proto, "critical", "只允许 SSH 协议 2")
	} else {
		add("Protocol", proto, "ok", "")
	}

	pb, _ := json.Marshal(map[string]any{"findings": findings, "checkedAt": time.Now()})
	return true, string(pb)
}

// ---- spool ----

func (c *client) flushSpool() {
	f, err := os.Open(spoolPath)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() && n < 200 {
		var e map[string]any
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if c.send(map[string]any{"type": "event", "event": e}) == nil {
			n++
		}
	}
	_ = os.Remove(spoolPath)
}

func doctor() {
	fmt.Println("环境自检：")
	fmt.Printf("  版本: %s (proto %s)\n", buildinfo.Version, agentproto.Proto)
	hi := collectHostInfo()
	fmt.Printf("  系统: %s %s (%s/%s)\n", hi.OSName, hi.OSVersion, hi.OS, hi.Arch)
	if hi.Kernel != "" {
		fmt.Println("  内核: " + hi.Kernel)
	}
	if hi.DeviceModel != "" {
		fmt.Println("  机型: " + hi.DeviceModel)
	}
	fmt.Println("  能力: " + strings.Join(agentCaps(), ","))
	fmt.Println("  配置: " + confPath)
	fmt.Println("  状态: " + stateDir)
	if logPath != "" {
		fmt.Println("  日志: " + logPath)
	}
	if !isRoot() {
		fmt.Println("  [!] 非 root/非管理员：特权动作将不可用")
	} else {
		fmt.Println("  [ok] root/管理员")
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/run/systemd/system"); err != nil {
			fmt.Println("  [!] 未检测到 systemd")
		} else {
			fmt.Println("  [ok] systemd")
		}
		if _, err := os.Stat("/etc/ssh/sshd_config"); err == nil {
			fmt.Println("  [ok] sshd_config 可读")
		}
		if pol := currentPolicy(); pol.Enabled {
			fmt.Printf("  [ok] 主动防御已启用（SSH：%ds 内 ≥%d 次失败 → 封禁 %ds，自动封禁=%v）\n",
				pol.SSH.WindowSecs, pol.SSH.MaxFails, pol.SSH.BanSeconds, pol.SSH.AutoBan)
		} else {
			fmt.Println("  [!] 主动防御未启用（等待面板下发策略）")
		}
		for _, p := range []string{"/var/log/auth.log", "/var/log/secure"} {
			if _, err := os.Stat(p); err == nil {
				fmt.Println("  [ok] 日志源 " + p)
			}
		}
	} else {
		fmt.Println("  [i] 当前平台提供：指标、系统信息、文件传输、端口转发、交互终端、安装/卸载/自动升级")
	}
	cfg := loadConfig()
	if cfg.Panel == "" {
		fmt.Println("  [!] 未配置面板地址")
	} else {
		fmt.Println("  [ok] 面板 " + cfg.Panel)
	}
	// 时钟偏移（超过 30s 会让日志判定失准）
	if skew, err := httpGetInt(cfg.Panel); err == nil {
		if skew > 30 || skew < -30 {
			fmt.Printf("  [!] 时钟偏移 %d 秒，请校准 NTP\n", skew)
		} else {
			fmt.Println("  [ok] 时钟偏移正常")
		}
	}
}

// httpGetInt 取面板时间与本地时间的差值（秒）。
func httpGetInt(panel string) (int64, error) {
	p := strings.TrimRight(panel, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", p+"/api/agent/time", nil)
	resp, err := panelHTTPClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var v struct {
		Ts int64 `json:"ts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return 0, err
	}
	return v.Ts - time.Now().Unix(), nil
}

func wsURL(panel string) string {
	p := strings.TrimRight(panel, "/")
	switch {
	case strings.HasPrefix(p, "https://"):
		p = "wss://" + strings.TrimPrefix(p, "https://")
	case strings.HasPrefix(p, "http://"):
		p = "ws://" + strings.TrimPrefix(p, "http://")
	default:
		p = "ws://" + p
	}
	return p + "/api/agent/ws"
}

// s 宽松取字符串，避免 Agent 侧 JSON 类型差异导致 panic。
func s(v any) string {
	if x, ok := v.(string); ok {
		return x
	}
	return ""
}

// num 宽松取数字（JSON 解码后可能是 float64 / json.Number / int）。
func num(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case float32:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case uint:
		return int64(x)
	case uint64:
		return int64(x)
	}
	return 0
}
