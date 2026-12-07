package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"

	"zjpanel/backend/internal/agentbin"
	"zjpanel/backend/internal/pkg"
)

// ScriptParams 安装脚本参数。PanelURL 必须是目标机能访问到的面板地址
// （域名或 IP:端口），否则 Agent 回连会失败。SHAs 由面板按平台注入，脚本内校验。
type ScriptParams struct {
	PanelURL string
	Token    string
	Version  string
	SHAs     map[string]string // key: linux/amd64、darwin/arm64...
}

// InstallSHAs 汇总面板可下发的 Unix/Windows Agent 摘要；缺失平台由脚本报错。
func InstallSHAs(cfg *pkg.Config) map[string]string {
	out := map[string]string{}
	for _, t := range []string{
		"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64",
		"windows/amd64", "windows/arm64",
	} {
		goos, arch, _ := strings.Cut(t, "/")
		if sha, _, ok := agentbin.SHA(cfg, goos, arch); ok {
			out[t] = sha
		}
	}
	return out
}

// InstallScript 生成幂等的 Linux/macOS 安装脚本（目标机自检 uname）。
// 已装同版本 → 重写配置并重启；版本不同 → 停旧服务、切新槽、启动。
func InstallScript(p ScriptParams) string {
	panel := strings.TrimRight(p.PanelURL, "/")
	if panel == "" {
		panel = "http://127.0.0.1:9000"
	}
	shaCase := func(key string) string { return strings.TrimSpace(p.SHAs[key]) }
	return fmt.Sprintf(`#!/bin/sh
# ZJPanel 主机 Agent 安装脚本（由面板生成，可审阅）
set -eu

PANEL=%q
TOKEN=%q
VERSION=%q
DIR=/usr/local/lib/zjagent

say() { echo "[zjagent] $*"; }
fail() { echo "[zjagent] 失败: $*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || fail "需要 root 权限（请用 root 或 sudo 执行）"

OSNAME=$(uname -s 2>/dev/null || echo unknown)
case "$OSNAME" in
  Linux) OS=linux ;;
  Darwin) OS=darwin ;;
  *) fail "不支持的平台: $OSNAME" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) fail "不支持的架构: $(uname -m)" ;;
esac

case "$OS/$ARCH" in
  linux/amd64) WANT=%q ;;
  linux/arm64) WANT=%q ;;
  darwin/amd64) WANT=%q ;;
  darwin/arm64) WANT=%q ;;
  *) fail "面板未内置 $OS/$ARCH Agent" ;;
esac
[ -n "$WANT" ] || fail "面板未内置 $OS/$ARCH Agent（请用正式构建）"
if [ "$OS" = "linux" ]; then
  command -v systemctl >/dev/null 2>&1 || fail "需要 systemd（当前 Linux 环境不支持）"
fi

DL="$PANEL/api/agent/bin/os/$OS/$ARCH?token=$TOKEN"
TMP=$(mktemp -d "${TMPDIR:-/tmp}/zjagent.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
say "下载 Agent ($OS/$ARCH)"
if command -v curl >/dev/null 2>&1; then
  curl -fsSL "$DL" -o "$TMP/zjagent" || fail "下载失败：目标机无法访问 $PANEL"
elif command -v wget >/dev/null 2>&1; then
  wget -q "$DL" -O "$TMP/zjagent" || fail "下载失败：目标机无法访问 $PANEL"
else
  fail "缺少 curl 或 wget"
fi
if command -v sha256sum >/dev/null 2>&1; then
  GOT=$(sha256sum "$TMP/zjagent" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
  GOT=$(shasum -a 256 "$TMP/zjagent" | awk '{print $1}')
else
  fail "缺少 sha256sum/shasum，无法校验二进制"
fi
[ "$WANT" = "$GOT" ] || fail "二进制校验失败"

mkdir -p "$DIR/versions/$VERSION"
# 先写同目录临时名再 rename：同版本正在运行时 install 直接覆盖会 ETXTBSY，rename 不会。
install -m 0755 "$TMP/zjagent" "$DIR/versions/$VERSION/zjagent.new"
mv -f "$DIR/versions/$VERSION/zjagent.new" "$DIR/versions/$VERSION/zjagent"
ln -sfn "$DIR/versions/$VERSION/zjagent" /usr/local/bin/zjagent

if [ "$OS" = "linux" ]; then
  CONF=/etc/zjagent
  STATE=/var/lib/zjagent
  mkdir -p "$CONF" "$STATE"
  cat > "$CONF/agent.json" <<EOF
{"panel":"$PANEL","token":"$TOKEN","version":"$VERSION"}
EOF
  chmod 600 "$CONF/agent.json"
  cat > /etc/systemd/system/zjagent.service <<EOF
[Unit]
Description=ZJPanel Host Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/zjagent run --config /etc/zjagent/agent.json
Restart=always
RestartSec=5
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable zjagent >/dev/null 2>&1 || true
  systemctl restart zjagent
  sleep 1
  systemctl is-active --quiet zjagent || fail "服务未启动，请查看 journalctl -u zjagent -n 50"
else
  CONF=/usr/local/etc/zjagent
  STATE=/var/lib/zjagent
  PLIST=/Library/LaunchDaemons/com.zjpanel.zjagent.plist
  mkdir -p "$CONF" "$STATE"
  cat > "$CONF/agent.json" <<EOF
{"panel":"$PANEL","token":"$TOKEN","version":"$VERSION"}
EOF
  chmod 600 "$CONF/agent.json"
  cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.zjpanel.zjagent</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/local/bin/zjagent</string>
    <string>run</string>
    <string>--config</string>
    <string>/usr/local/etc/zjagent/agent.json</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>5</integer>
  <key>StandardOutPath</key><string>/var/log/zjagent.log</string>
  <key>StandardErrorPath</key><string>/var/log/zjagent.log</string>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
</dict>
</plist>
EOF
  chmod 644 "$PLIST"
  launchctl bootout system/com.zjpanel.zjagent >/dev/null 2>&1 || true
  launchctl bootstrap system "$PLIST"
  launchctl enable system/com.zjpanel.zjagent >/dev/null 2>&1 || true
  launchctl kickstart -k system/com.zjpanel.zjagent
  sleep 1
  launchctl print system/com.zjpanel.zjagent >/dev/null 2>&1 || fail "LaunchDaemon 未启动，请查看 /var/log/zjagent.log"
fi
say "安装完成，版本 $VERSION，面板 $PANEL"
`, panel, p.Token, p.Version,
		shaCase("linux/amd64"), shaCase("linux/arm64"),
		shaCase("darwin/amd64"), shaCase("darwin/arm64"))
}

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// InstallPowerShell 生成 Windows 安装脚本：管理员 PowerShell 执行，
// 安装为原生服务（SCM），配置 ACL 只允许 SYSTEM/Administrators。
func InstallPowerShell(p ScriptParams) string {
	panel := strings.TrimRight(p.PanelURL, "/")
	if panel == "" {
		panel = "http://127.0.0.1:9000"
	}
	sha := func(arch string) string { return strings.TrimSpace(p.SHAs["windows/"+arch]) }
	return fmt.Sprintf(`# ZJPanel 主机 Agent 安装脚本（Windows，管理员 PowerShell）
$ErrorActionPreference = 'Stop'
$Panel = %s
$Token = %s
$Version = %s
$Shas = @{ amd64 = %s; arm64 = %s }

$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  throw '需要管理员权限：请以管理员身份打开 PowerShell'
}
try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 } catch {}

$Arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') { 'arm64' } else { 'amd64' }
$Want = $Shas[$Arch]
if ([string]::IsNullOrWhiteSpace($Want)) { throw "面板未内置 windows/$Arch Agent" }

$Url = "$Panel/api/agent/bin/os/windows/$Arch?token=$Token"
$Tmp = Join-Path $env:TEMP "zjagent-$Version.exe"
Write-Host "[zjagent] 下载 Agent (windows/$Arch)"
Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $Tmp
$Got = (Get-FileHash -Algorithm SHA256 -Path $Tmp).Hash.ToLower()
if ($Got -ne $Want.ToLower()) { Remove-Item $Tmp -Force; throw '二进制校验失败' }

$InstallRoot = Join-Path $env:ProgramFiles 'ZJPanel\Agent'
$VerDir = Join-Path $InstallRoot "versions\$Version"
$DataDir = Join-Path $env:ProgramData 'ZJPanel\Agent'
New-Item -ItemType Directory -Force -Path $VerDir, $DataDir | Out-Null
$Exe = Join-Path $VerDir 'zjagent.exe'
if (Get-Service zjagent -ErrorAction SilentlyContinue) {
  Stop-Service zjagent -Force -ErrorAction SilentlyContinue
  Start-Sleep -Seconds 1
}
Copy-Item -Force $Tmp $Exe
Remove-Item $Tmp -Force -ErrorAction SilentlyContinue

$Cfg = Join-Path $DataDir 'agent.json'
$Json = @{ panel = $Panel; token = $Token; version = $Version } | ConvertTo-Json -Compress
[IO.File]::WriteAllText($Cfg, $Json, (New-Object System.Text.UTF8Encoding($false)))
icacls $DataDir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
icacls $Cfg /inheritance:r /grant:r '*S-1-5-18:F' '*S-1-5-32-544:F' | Out-Null

$Bin = '"' + $Exe + '" run --service --config "' + $Cfg + '"'
if (Get-Service zjagent -ErrorAction SilentlyContinue) {
  & sc.exe config zjagent binPath= $Bin start= auto | Out-Null
} else {
  New-Service -Name zjagent -BinaryPathName $Bin -DisplayName 'ZJPanel Agent' -StartupType Automatic | Out-Null
}
& sc.exe failure zjagent reset= 86400 actions= restart/5000/restart/5000/restart/5000 | Out-Null
Start-Service zjagent
Start-Sleep -Seconds 1
if ((Get-Service zjagent).Status -ne 'Running') { throw '服务未启动，请查看事件查看器或 %%ProgramData%%\ZJPanel\Agent\agent.log' }
Write-Host "[zjagent] 安装完成，版本 $Version，面板 $Panel"
`, psQuote(panel), psQuote(p.Token), psQuote(p.Version), psQuote(sha("amd64")), psQuote(sha("arm64")))
}

// UninstallScript 本机卸载脚本（Linux；也可由管理员直接在目标机执行）。
func UninstallScript(purge bool) string {
	state := ""
	if purge {
		state = `rm -rf /var/lib/zjagent`
	}
	return fmt.Sprintf(`#!/bin/sh
set -eu
say() { echo "[zjagent] $*"; }
systemctl stop zjagent 2>/dev/null || true
systemctl disable zjagent 2>/dev/null || true
rm -f /etc/systemd/system/zjagent.service
systemctl daemon-reload 2>/dev/null || true
# 清理面板托管的独立 nft 表，避免卸载后残留 default drop 把管理面关在门外
command -v nft >/dev/null 2>&1 && nft delete table inet zjpanel 2>/dev/null || true
if [ -f /var/lib/zjagent/firewall.ufw.bak ]; then
  say "检测到曾接管 ufw：如需恢复请执行 ufw enable（原状态见 /var/lib/zjagent/firewall.ufw.bak）"
fi
if [ -f /var/lib/zjagent/firewall.firewalld.bak ]; then
  say "检测到曾接管 firewalld：如需恢复请执行 systemctl enable --now firewalld"
fi
rm -rf /usr/local/lib/zjagent
rm -f /usr/local/bin/zjagent
rm -rf /etc/zjagent
%s
say "已卸载 ZJPanel Agent"
`, state)
}

// PanelWS 由面板 HTTP 地址推导 Agent 的 WebSocket 端点。
func PanelWS(panelHTTP string) string {
	p := strings.TrimRight(panelHTTP, "/")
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

// FileSHA256 计算文件摘要（外部回退二进制/测试用）。
func FileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// RunScript 通过 SSH 执行安装脚本并返回合并输出。
// 只用于「引导」这一件事；常驻控制走 WebSocket，不复用交互式终端。
func RunScript(client *ssh.Client, script string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	out, err := sess.CombinedOutput(script)
	if err != nil {
		return string(out), fmt.Errorf("远程执行失败: %w", err)
	}
	return string(out), nil
}
