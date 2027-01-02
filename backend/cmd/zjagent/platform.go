// 平台相关路径、能力位、HTTP 客户端与自升级/自卸载辅助。
//
// 目标：Linux systemd、macOS LaunchDaemon、Windows 服务三种常驻形态共用同一套
// 采集/传输实现；Linux 的防火墙、防御、审计、端口转发能力只在 Linux 暴露。
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/pkg"
)

// ---- 路径 ----

type agentPaths struct {
	Config string
	State  string
	Log    string
}

func defaultPaths() agentPaths {
	switch runtime.GOOS {
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		base := filepath.Join(pd, "ZJPanel", "Agent")
		return agentPaths{Config: filepath.Join(base, "agent.json"), State: base, Log: filepath.Join(base, "agent.log")}
	case "darwin":
		return agentPaths{Config: "/usr/local/etc/zjagent/agent.json", State: "/var/lib/zjagent"}
	default:
		return agentPaths{Config: "/etc/zjagent/agent.json", State: "/var/lib/zjagent"}
	}
}

var (
	confPath    = defaultPaths().Config
	stateDir    = defaultPaths().State
	logPath     = defaultPaths().Log
	spoolPath   = filepath.Join(stateDir, "events.jsonl")
	defensePath = filepath.Join(stateDir, "defense.json")
	fwStatePath = filepath.Join(stateDir, "fw_state.json")
)

// initPaths 应用 --config/--state-dir/--log；派生路径同步更新，测试也可直接改这些变量。
func initPaths(conf, state, log string) {
	p := defaultPaths()
	if strings.TrimSpace(conf) != "" {
		p.Config = conf
	}
	if strings.TrimSpace(state) != "" {
		p.State = state
	}
	if strings.TrimSpace(log) != "" {
		p.Log = log
	}
	confPath, stateDir, logPath = p.Config, p.State, p.Log
	spoolPath = filepath.Join(stateDir, "events.jsonl")
	defensePath = filepath.Join(stateDir, "defense.json")
	fwStatePath = filepath.Join(stateDir, "fw_state.json")
}

// initPathsFromArgs 在 main 入口按子命令参数统一初始化，保证 uninstall/audit/doctor
// 也能使用自定义 --config/--state-dir。
func initPathsFromArgs(args []string) {
	initPaths(flagValue(args, "--config"), flagValue(args, "--state-dir"), flagValue(args, "--log"))
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, name+"=") {
			return strings.TrimPrefix(a, name+"=")
		}
	}
	return ""
}

// ---- 能力位 ----

// agentCaps 当前平台实际能执行的指令类别。面板据此隐藏/禁用入口。
//
// portfwd 在 Windows 上同样可用：数据面是纯用户态 TCP/UDP 转发，不依赖 nftables；
// 内核放行改为 Windows 防火墙入站规则（见 portfwd_firewall_windows.go）。
func agentCaps() []string {
	// browse 是全平台只读目录浏览，供面板路径选择器使用（fileRoots 非空时受限）；
	// fsresolve 在其上增加「文件自身/不存在前缀补全」的路径解析（fs_list mode=resolve），
	// 面板据此让运维 Agent 的文件引用跨平台可用，旧 Agent 只回退到纯目录浏览。
	// fsread/fswrite 是文件内容读写（fs_read/fs_write），让没有 SSH 凭据的
	// Agent 托管主机也能被运维 Agent 的 read_file/write_file/edit_file 操作。
	// fsreadwin 是 fs_read 的窗口读取（mode=window/stat：按字节游标/尾巴/行游标只传需要的片段），
	// 面板据此才敢对大文件分页；旧 Agent 没有该能力时回退「只读开头」的旧行为。
	// transferdir 是目录（递归）传输；旧 Agent 只认单文件，面板据此拦截，避免把
	// 目录帧流当成一个文件写坏目标机。
	// relay 是跨主机转发的面板中继接入，纯用户态出站 WS，Linux/Windows 都支持。
	// tunnel 是三层隧道（TUN 网卡 + 路由注入）：Linux /dev/net/tun、Windows Wintun、
	// macOS utun，三平台都具备。
	// exec 是非交互命令执行（host_exec 的 Agent 通道）：面板据此把命令下发给 Agent，
	// 不再要求目标机开放 SSH 或配置凭据；旧 Agent 没有该能力位，面板会提示升级。
	switch runtime.GOOS {
	case "linux":
		return []string{"metrics", "processes", "transfer", "transferdir", "browse", "fsresolve", "fsread", "fsreadwin", "fswrite", "fsmanage", "exec", "upgrade", "defense", "defense_v2", "honeypot", "audit", "firewall", "firewall_v2", "firewall_v3", "portfwd", "relay", "tunnel", "shell"}
	case "windows":
		return []string{"metrics", "processes", "transfer", "transferdir", "browse", "fsresolve", "fsread", "fsreadwin", "fswrite", "fsmanage", "exec", "upgrade", "portfwd", "relay", "tunnel", "shell"}
	default:
		return []string{"metrics", "processes", "transfer", "transferdir", "browse", "fsresolve", "fsread", "fsreadwin", "fswrite", "fsmanage", "exec", "upgrade", "relay", "tunnel", "shell"}
	}
}

func hasCap(cap string) bool {
	for _, c := range agentCaps() {
		if c == cap {
			return true
		}
	}
	return false
}

// linuxOnlyKinds 需要 Linux 内核/系统工具支撑的指令。非 Linux 平台显式返回
// unsupported，而不是伪装成「未知指令」，方便面板区分版本与平台差异。
var linuxOnlyKinds = map[string]bool{
	"defense_sessions": true,
	"system_audit":     true, "software_audit": true, "docker_audit": true, "defense_action": true,
	"ssh_audit": true, "accounts_audit": true, "persistence_audit": true,
	"exposure_audit": true, "webshell_audit": true,
	"firewall_status": true, "fw.status": true,
	"firewall_apply": true, "fw.apply": true,
	"firewall_confirm": true, "fw.confirm": true,
	"firewall_rollback": true, "fw.rollback": true,
	"firewall_takeover": true, "fw.takeover": true,
	"firewall_panic": true, "fw.panic": true,
	"ban_ip": true, "unban_ip": true, "defense_policy": true,
}

func unsupportedKind(kind string) (bool, string) {
	if runtime.GOOS == "linux" || !linuxOnlyKinds[kind] {
		return false, ""
	}
	return true, fmt.Sprintf("unsupported: kind=%s platform=%s required=linux+nftables", kind, runtime.GOOS)
}

// ---- 日志 ----

var (
	logMu   sync.Mutex
	logFile *os.File
)

// openLog 打开持久日志。Windows 服务没有 stdout，必须落文件；Linux/macOS 由
// systemd/journald 或 launchd StandardOutPath 接管，默认不重复开文件。
func openLog() {
	if logPath == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	logMu.Lock()
	if logFile != nil {
		_ = logFile.Close()
	}
	logFile = f
	logMu.Unlock()
}

func logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	line := time.Now().Format("2006-01-02 15:04:05") + " " + msg
	logMu.Lock()
	fmt.Println(msg)
	if logFile != nil {
		_, _ = logFile.WriteString(line + "\n")
	}
	logMu.Unlock()
}

// ---- 面板 HTTP 客户端（传输/升级共用） ----

// panelHTTPClient 不设总 Timeout（大文件传输需要长连接），只限制建连/TLS/响应头；
// 支持纯 IP + 自签证书：ZJAGENT_CA_FILE 指定 CA，或 ZJAGENT_INSECURE_TLS=1 显式跳过校验。
func panelHTTPClient() *http.Client {
	return newPanelHTTPClient(60 * time.Second)
}

// panelStreamHTTPClient 文件传输专用：不限制响应头等待时间。
// 源端上传是「先把整个文件推给面板，面板收完才回 200」，所以响应头必然在传输结束后
// 才到；沿用 60s 的 ResponseHeaderTimeout 会让任何超过一分钟的大文件在源端被判失败
// （面板侧表现为 io: read/write on closed pipe，日志里正好是 1m0s 断开）。
func panelStreamHTTPClient() *http.Client {
	return newPanelHTTPClient(0)
}

func newPanelHTTPClient(respHeaderTimeout time.Duration) *http.Client {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("ZJAGENT_INSECURE_TLS"))); v == "1" || v == "true" {
		tlsCfg.InsecureSkipVerify = true // 明确由运维开启，仅用于无域名自签面板
	}
	if caFile := strings.TrimSpace(os.Getenv("ZJAGENT_CA_FILE")); caFile != "" {
		if pem, err := os.ReadFile(caFile); err == nil {
			pool := x509.NewCertPool()
			if pool.AppendCertsFromPEM(pem) {
				tlsCfg.RootCAs = pool
			}
		}
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSClientConfig:       tlsCfg,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: respHeaderTimeout,
		},
	}
}

// ---- 安装/升级路径 ----

func programFilesDir() string {
	if v := os.Getenv("ProgramFiles"); v != "" {
		return v
	}
	return `C:\Program Files`
}

func installRoot() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(programFilesDir(), "ZJPanel", "Agent")
	}
	return "/usr/local/lib/zjagent"
}

func installBinPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(installRoot(), "zjagent.exe")
	}
	return "/usr/local/bin/zjagent"
}

func versionDir(ver string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(installRoot(), "versions", ver, "zjagent.exe")
	}
	return filepath.Join(installRoot(), "versions", ver, "zjagent")
}

var versionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func validVersion(v string) bool {
	return versionRe.MatchString(v)
}

// scheduleServiceRestart 切换新二进制后重启服务。
// Windows 不能覆盖运行中的 exe，也不能用 symlink 切槽：走 detached .ps1 改 SCM binPath。
func scheduleServiceRestart(newBin string) {
	switch runtime.GOOS {
	case "linux":
		go func() {
			time.Sleep(2 * time.Second)
			_ = pkg.Command("systemctl", "restart", "zjagent").Run()
		}()
	case "darwin":
		go func() {
			time.Sleep(2 * time.Second)
			_ = pkg.Command("launchctl", "kickstart", "-k", "system/com.zjpanel.zjagent").Run()
		}()
	case "windows":
		writeAndLaunchPowerShell(fmt.Sprintf(`
Start-Sleep -Seconds 2
Stop-Service zjagent -Force -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 500
# binPath 内层引号必须转义成 \"，否则 PS 5.1 按空格拆参数，路径被截成 C:\Program。
$bin = '\"' + %s + '\" run --service --config \"' + %s + '\"'
sc.exe config zjagent binPath= $bin start= auto | Out-Null
Start-Service zjagent
`, psSingleQuote(newBin), psSingleQuote(confPath)))
	}
}

func psSingleQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// scheduleWindowsUpgrade 仅作为派生辅助进程失败时的兜底：停服务、等真正停稳、
// 替换 exe、回读 binPath 校验、启动服务，任一步失败都把原因写盘并回滚。
//
// 相比上一版修正了三处会导致「静默失败」的问题：
//   - 固定 500ms 后就开始 Copy，服务没停稳时必然 access denied；
//   - `sc.exe config` 之后没有回读，binPath 被截断也不知道；
//   - 失败后不落盘也不上报，面板只能看到 Agent 还是旧版本。
func scheduleWindowsUpgrade(newPath, dst string) error {
	resultPath := filepath.Join(stateDir, upgradeResultFile)
	// 用 here-string 写结果文件，避免在 PS 里手工拼 JSON 引号。
	writeFail := func(stage string) string {
		return fmt.Sprintf(`
  $r = @{ ok = $false; target = %s; error = %s; time = (Get-Date).ToString('o') } | ConvertTo-Json -Compress
  Set-Content -Path %s -Value $r -Encoding ASCII
`, psSingleQuote(dst), psSingleQuote(stage), psSingleQuote(resultPath))
	}
	writeOK := fmt.Sprintf(`
  $r = @{ ok = $true; target = %s; time = (Get-Date).ToString('o') } | ConvertTo-Json -Compress
  Set-Content -Path %s -Value $r -Encoding ASCII
`, psSingleQuote(dst), psSingleQuote(resultPath))

	body := fmt.Sprintf(`
Start-Sleep -Seconds 2
Stop-Service zjagent -Force -ErrorAction SilentlyContinue
# 等服务真正停稳（最多 60s）：运行中的 exe 无法覆盖，过早 Copy 会 access denied。
$stopped = $false
for ($i = 0; $i -lt 120; $i++) {
  $svc = Get-Service zjagent -ErrorAction SilentlyContinue
  if (-not $svc -or $svc.Status -eq 'Stopped') { $stopped = $true; break }
  Start-Sleep -Milliseconds 500
}
if (-not $stopped) {
%s  Start-Service zjagent -ErrorAction SilentlyContinue
  exit 1
}
$copied = $false
for ($i = 0; $i -lt 30; $i++) {
  try {
    Copy-Item -Force %s %s -ErrorAction Stop
    $copied = $true
    break
  } catch {
    Start-Sleep -Milliseconds 500
  }
}
if (-not $copied) {
%s  Start-Service zjagent -ErrorAction SilentlyContinue
  exit 1
}
Remove-Item -Force %s -ErrorAction SilentlyContinue
# 同 scheduleServiceRestart：内层引号必须转义，否则 binPath 被截断成 C:\Program。
$bin = '\"' + %s + '\" run --service --config \"' + %s + '\"'
sc.exe config zjagent binPath= $bin start= auto | Out-Null
# 回读校验：sc 静默失败时 binPath 仍是旧值，启动的就还是旧版本。
$actual = (Get-CimInstance Win32_Service -Filter "Name='zjagent'").PathName
if (-not $actual -or -not $actual.Contains(%s)) {
%s  Start-Service zjagent -ErrorAction SilentlyContinue
  exit 1
}
Start-Service zjagent
Start-Sleep -Seconds 2
if ((Get-Service zjagent -ErrorAction SilentlyContinue).Status -ne 'Running') {
%s  exit 1
}
%s
`, writeFail("等待服务停止超时（可能是旧进程未退出）"),
		psSingleQuote(newPath), psSingleQuote(dst),
		writeFail("替换二进制失败（文件被占用）"),
		psSingleQuote(newPath),
		psSingleQuote(dst), psSingleQuote(confPath), psSingleQuote(dst),
		writeFail("binPath 回读不一致"),
		writeFail("服务未能启动"),
		writeOK)

	helper := filepath.Join(os.TempDir(), fmt.Sprintf("zjagent-helper-%d.ps1", time.Now().UnixNano()))
	if err := os.WriteFile(helper, []byte(body), 0o600); err != nil {
		return fmt.Errorf("写入升级辅助脚本失败: %w", err)
	}
	cmd := pkg.Command("powershell.exe", "-NoProfile", "-NonInteractive",
		"-ExecutionPolicy", "Bypass", "-WindowStyle", "Hidden", "-File", helper)
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 PowerShell 失败: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// writeAndLaunchPowerShell 写临时 .ps1 并脱离当前进程执行；用于 Windows 服务
// 停止后切换 binPath（比 .cmd 的引号解析可靠）。
func writeAndLaunchPowerShell(body string) {
	helper := filepath.Join(os.TempDir(), fmt.Sprintf("zjagent-helper-%d.ps1", time.Now().UnixNano()))
	if err := os.WriteFile(helper, []byte(body), 0o700); err != nil {
		logf("写入升级辅助脚本失败: %v", err)
		return
	}
	cmd := pkg.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", helper)
	cmd.Stdout = nil
	cmd.Stderr = nil
	_ = cmd.Start()
}

// startUninstall 由独立子进程完成停服务/删文件，避免运行中的进程删自己。
func startUninstall(purge bool) {
	switch runtime.GOOS {
	case "windows":
		purgeLine := ""
		if purge {
			purgeLine = fmt.Sprintf("rmdir /s /q \"%s\" >nul 2>&1", filepath.Dir(confPath))
		}
		writeAndLaunchWindowsHelper(fmt.Sprintf(`
@echo off
ping -n 3 127.0.0.1 >nul 2>&1
sc.exe stop zjagent >nul 2>&1
sc.exe delete zjagent >nul 2>&1
rmdir /s /q "%s" >nul 2>&1
%s
`, installRoot(), purgeLine))
	case "darwin":
		state := ""
		if purge {
			state = "rm -rf " + shellQuote(stateDir)
		}
		script := fmt.Sprintf(`
rm -f /Library/LaunchDaemons/com.zjpanel.zjagent.plist
rm -rf /usr/local/lib/zjagent /usr/local/bin/zjagent /usr/local/etc/zjagent
%s
# 最后再卸载 launchd job；它可能立刻杀掉当前进程，所以放在最后。
launchctl bootout system/com.zjpanel.zjagent >/dev/null 2>&1 || true
`, state)
		go func() {
			time.Sleep(2 * time.Second)
			_ = pkg.Command("sh", "-c", script).Run()
		}()
	default:
		state := ""
		if purge {
			state = "rm -rf " + shellQuote(stateDir)
		}
		script := fmt.Sprintf(`
systemctl disable zjagent >/dev/null 2>&1 || true
rm -f /etc/systemd/system/zjagent.service
systemctl daemon-reload >/dev/null 2>&1 || true
command -v nft >/dev/null 2>&1 && nft delete table inet zjpanel >/dev/null 2>&1 || true
rm -rf /usr/local/lib/zjagent /usr/local/bin/zjagent /etc/zjagent
%s
# 最后停服务；systemd 会杀掉当前进程，放在最后保证文件已清理。
systemctl stop zjagent >/dev/null 2>&1 || true
`, state)
		go func() {
			time.Sleep(2 * time.Second)
			_ = pkg.Command("sh", "-c", script).Run()
		}()
	}
}

func writeAndLaunchWindowsHelper(body string) {
	helper := filepath.Join(os.TempDir(), fmt.Sprintf("zjagent-helper-%d.cmd", time.Now().UnixNano()))
	if err := os.WriteFile(helper, []byte(body), 0o700); err != nil {
		logf("写入卸载/升级辅助脚本失败: %v", err)
		return
	}
	cmd := pkg.Command("cmd.exe", "/c", helper)
	cmd.Stdout = nil
	cmd.Stderr = nil
	_ = cmd.Start()
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runAsService 由 service_windows.go 提供；非 Windows 返回 false，调用方回退控制台模式。
func runServiceLoop(fn func(context.Context)) bool {
	return runAsService(fn)
}
