package agent

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestPanelWS(t *testing.T) {
	cases := map[string]string{
		"https://panel.example.com": "wss://panel.example.com/api/agent/ws",
		"http://1.2.3.4:9000/":      "ws://1.2.3.4:9000/api/agent/ws",
		"panel.example.com":         "ws://panel.example.com/api/agent/ws",
	}
	for in, want := range cases {
		if got := PanelWS(in); got != want {
			t.Fatalf("PanelWS(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestInstallScriptIsIdempotentAndGuarded(t *testing.T) {
	s := InstallScript(ScriptParams{
		PanelURL: "https://panel.example.com", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"linux/amd64": "abc", "darwin/arm64": "def"},
	})
	for _, want := range []string{
		"set -eu",
		"id -u",     // 必须 root 才继续
		"systemctl", // 依赖 systemd
		"sha256sum", // Linux 校验二进制
		"shasum",    // macOS 校验二进制
		"launchctl", // macOS LaunchDaemon
		"com.zjpanel.zjagent",
		"versions/$VERSION", // 双槽版本目录
		"ln -sfn",           // symlink 原子切换
		"/etc/systemd/system/zjagent.service",
		"https://panel.example.com",
		"tok123",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("安装脚本缺少关键片段 %q", want)
		}
	}
}

// 回归：/usr/local/bin 在精简镜像上可能不存在，set -eu 下 ln 失败会中断安装。
func TestInstallScriptCreatesBinDir(t *testing.T) {
	s := InstallScript(ScriptParams{
		PanelURL: "http://1.2.3.4:9000", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"linux/amd64": "abc"},
	})
	link := strings.Index(s, "ln -sfn")
	if link < 0 {
		t.Fatal("安装脚本应创建 /usr/local/bin/zjagent 软链")
	}
	if !strings.Contains(s[:link], "mkdir -p /usr/local/bin") {
		t.Fatal("ln 之前必须 mkdir -p /usr/local/bin，否则精简镜像上安装中断")
	}
}

func TestInstallScriptSHAUsesDefinedVar(t *testing.T) {
	s := InstallScript(ScriptParams{
		PanelURL: "http://1.2.3.4:9000", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"linux/amd64": "abc123"},
	})
	// 回归：脚本 set -u，校验段曾误用未定义的小写 $tmp，导致 `tmp: unbound variable` + 退出 12。
	if strings.Contains(s, "$tmp") {
		t.Fatalf("校验段引用了未定义变量 $tmp:\n%s", s)
	}
	if !strings.Contains(s, `sha256sum "$TMP/zjagent"`) {
		t.Fatalf("校验段应使用脚本内已定义的 $TMP")
	}
	if !strings.Contains(s, "abc123") {
		t.Fatalf("校验段应带上期望摘要")
	}
	// 有 shell 时做语法检查（Windows 开发机的 sh 可能是 WSL 转发，容易误判，直接跳过）。
	if runtime.GOOS == "windows" {
		t.Log("Windows 开发机跳过 sh 语法检查")
		return
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		if shell, err = exec.LookPath("bash"); err != nil {
			t.Log("本机无 sh/bash，跳过语法检查")
			return
		}
	}
	f := t.TempDir() + "/install.sh"
	if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(shell, "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("安装脚本语法错误: %v\n%s", err, out)
	}
}

func TestInstallPowerShell(t *testing.T) {
	s := InstallPowerShell(ScriptParams{
		PanelURL: "http://1.2.3.4:9000", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"windows/amd64": "winamd64", "windows/arm64": "winarm64"},
	})
	for _, want := range []string{
		"Administrator", "Get-FileHash", "windows/${Arch}", "winamd64", "winarm64",
		"New-Service", "sc.exe failure", "run --service", "icacls", "zjagent.exe",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("PowerShell 安装脚本缺少关键片段 %q", want)
		}
	}
}

// 回归：URL 里 "$Arch?token=" 会把 ? 并进变量名，实测插值成 "=abc123"，
// 请求落到 /api/agent/bin/os/windows/=abc123 拿到 400 unsupported platform。
// 路径变量必须写成 ${Arch}。
func TestInstallPowerShellURLUsesBracedArch(t *testing.T) {
	s := InstallPowerShell(ScriptParams{
		PanelURL: "https://panel.example.com", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"windows/amd64": "abc"},
	})
	if strings.Contains(s, "/windows/$Arch?") {
		t.Fatalf("URL 里 $Arch 后紧跟 ? 会被 PowerShell 并成变量名，必须写 ${Arch}")
	}
	if !strings.Contains(s, `/api/agent/bin/os/windows/${Arch}?token=$Token`) {
		t.Fatalf("下载 URL 应使用 ${Arch} 插值")
	}
}

// 回归：PS 5.1 传原生参数时会把 binPath 里未转义的引号按空格拆开
// （实测切成 "C:\Program" + "Files\..."），服务因此指向错误路径。
func TestInstallPowerShellEscapesBinPathQuotes(t *testing.T) {
	s := InstallPowerShell(ScriptParams{
		PanelURL: "http://1.2.3.4:9000", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"windows/amd64": "abc"},
	})
	if !strings.Contains(s, `$BinArg = '\"' + $Exe`) {
		t.Fatalf("sc.exe 的 binPath 必须用转义引号 \\\" 拼装，否则路径被拆开")
	}
	if !strings.Contains(s, `binPath= $BinArg`) {
		t.Fatalf("sc.exe config 应使用转义后的 $BinArg")
	}
	// PS 5.1 的 Set-Service 没有 -BinaryPathName（PS 6+ 才有），用了会直接报错。
	if strings.Contains(s, "Set-Service") {
		t.Fatalf("PS 5.1 不支持 Set-Service -BinaryPathName")
	}
	// 回读校验：binPath 被截断时必须显式失败，而不是装完静默不启动。
	if !strings.Contains(s, "Win32_Service") || !strings.Contains(s, "PathName") {
		t.Fatalf("安装脚本应回读服务 binPath 做兜底校验")
	}
}

// PowerShell 语法检查：Windows 开发机用 powershell.exe -File 解析；
// 其他平台跳过（CI 上跑不到 PS 5.1）。
func TestInstallPowerShellParses(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("仅 Windows 可做 PowerShell 语法检查")
	}
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("本机没有 powershell.exe")
	}
	s := InstallPowerShell(ScriptParams{
		PanelURL: "https://panel.example.com", Token: "tok123", Version: "1.2.3",
		SHAs: map[string]string{"windows/amd64": "abc", "windows/arm64": "def"},
	})
	// PS 5.1 用 -File 读无 BOM 的 UTF-8 会按 ANSI 解码，中文注释可能被误判成语法错误；
	// 加 BOM 让编码显式化，这里验证的是语法而不是编码，所以带 BOM 写入。
	f := t.TempDir() + "/install.ps1"
	if err := os.WriteFile(f, append([]byte{0xEF, 0xBB, 0xBF}, []byte(s)...), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `$e=$null; $null=[System.Management.Automation.Language.Parser]::ParseFile('` +
		strings.ReplaceAll(f, `'`, `''`) + `',[ref]$null,[ref]$e); if ($e.Count -gt 0) { $e | % { Write-Host $_.Message }; exit 1 }`
	out, err := exec.Command(ps, "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		t.Fatalf("安装脚本 PowerShell 语法错误: %v\n%s", err, out)
	}
}

func TestProtocolOK(t *testing.T) {
	if !ProtocolOK(Proto) || !ProtocolOK("") {
		t.Fatal("当前协议版本应被接受")
	}
	if ProtocolOK("0") {
		t.Fatal("不兼容协议不应被接受")
	}
}

func TestUninstallScriptPurge(t *testing.T) {
	if !strings.Contains(UninstallScript(true), "/var/lib/zjagent") {
		t.Fatal("--purge 应清理状态目录")
	}
	if strings.Contains(UninstallScript(false), "rm -rf /var/lib/zjagent") {
		t.Fatal("默认卸载不应删除状态目录")
	}
}
