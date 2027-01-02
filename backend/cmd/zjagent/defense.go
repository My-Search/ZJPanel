// 主机防御：账号 / 持久化 / 暴露面基线审计，以及 nftables 主机层封禁。
//
// 设计约束：
//   - 只读审计绝不修改系统；封禁只操作独立表 inet zjpanel，不碰用户既有防火墙规则；
//   - 封禁项带 timeout，到期自动解封，避免永久锁死；
//   - 封禁按地址族自动选择集合，非法地址直接拒绝。
package main

import (
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"

	"zjpanel/backend/internal/pkg"
)

type banItem struct {
	IP      string `json:"ip"`
	Expires string `json:"expires,omitempty"`
}

// shadowPermOK 判定 /etc/shadow 的归属与权限是否合规：
// 属主必须为 root，属组必须为 shadow（部分发行版为 root），
// 且权限不得超出 0640（允许 0640/0600 等更严格组合，不允许组写/组执行/其他用户任何权限）。
func shadowPermOK(perm os.FileMode, owner, group string) bool {
	if owner != "root" || (group != "shadow" && group != "root") {
		return false
	}
	return perm&^0o640 == 0
}

// ---- 持久化基线 ----

var suspiciousRe = regexp.MustCompile(`(curl|wget|base64|/dev/tcp|bash -c|sh -c|nc |ncat|socat|/tmp/|/dev/shm)`)

// ---- Webshell 特征扫描 ----

var webRoots = []string{"/var/www", "/usr/share/nginx/html", "/www", "/home", "/opt"}

var webExts = map[string]bool{
	".php": true, ".phtml": true, ".php5": true, ".php7": true,
	".jsp": true, ".jspx": true, ".asp": true, ".aspx": true, ".ashx": true,
}

var webSkipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true}

type webPattern struct {
	re    *regexp.Regexp
	label string
	risk  string
}

var webPatterns = []webPattern{
	{regexp.MustCompile(`eval\s*\(\s*\$_(POST|GET|REQUEST|COOKIE|FILES)`), "php.eval", "critical"},
	{regexp.MustCompile(`assert\s*\(\s*\$_(POST|GET|REQUEST|COOKIE)`), "php.assert", "critical"},
	{regexp.MustCompile(`(system|exec|shell_exec|passthru|popen|proc_open)\s*\(\s*\$_(POST|GET|REQUEST)`), "php.command", "critical"},
	{regexp.MustCompile(`base64_decode\s*\(\s*\$_`), "php.decode", "critical"},
	{regexp.MustCompile(`preg_replace\s*\(\s*['"][^'"]*e['"]`), "php.replace", "warn"},
	{regexp.MustCompile(`Runtime\s*\.\s*getRuntime\s*\(\s*\)\s*\.\s*exec`), "java.runtime", "warn"},
	{regexp.MustCompile(`ProcessStartInfo`), "dotnet.process", "warn"},
}

// ---- 暴露面基线 ----

var riskyPorts = map[int]struct {
	Name string
	Risk string
}{
	21:    {"FTP", "warn"},
	23:    {"Telnet", "critical"},
	2375:  {"Docker API（未加密）", "critical"},
	3306:  {"MySQL", "critical"},
	5432:  {"PostgreSQL", "critical"},
	6379:  {"Redis", "critical"},
	9200:  {"Elasticsearch", "critical"},
	11211: {"Memcached", "critical"},
	27017: {"MongoDB", "critical"},
	5900:  {"VNC", "warn"},
}

// isLoopbackAddr 判断监听地址是否仅本机可达；0.0.0.0、私网 IP、公网 IP 都算对外/局域网暴露。
func isLoopbackAddr(addr string) bool {
	if addr == "0.0.0.0" || addr == "" {
		return false
	}
	if strings.HasPrefix(addr, "v6:") {
		// collectPorts 对 IPv6 只保留后 8 位，::1 的尾段是 00000001
		return addr == "v6:00000001"
	}
	ip := net.ParseIP(addr)
	return ip != nil && ip.IsLoopback()
}

// ---- nftables 主机层封禁（独立表，不动用户规则） ----

const zjTable = "zjpanel"

func nftRun(args ...string) (string, error) {
	out, err := pkg.Command("nft", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func ensureZJTable() error {
	return firewallRunner().EnsureBanTable()
}

func firewallStatus() (bool, string) {
	// 统一出口：系统防火墙状态 + 动态封禁 + 面板托管状态（见 firewall.go）。
	return true, firewallStatusJSON()
}

func banIP(p map[string]any) (bool, string) {
	// 与规则集重建互斥：apply 会整表替换并带回封禁集合，并发写入可能丢封禁。
	fwMu.Lock()
	defer fwMu.Unlock()
	ip := str(p["ip"])
	secs := intOf(p["seconds"], 3600)
	if ip == "" {
		return false, "缺少 IP"
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false, "仅支持合法 IP 地址"
	}
	ip = parsed.String()
	// 白名单保护：回环/面板地址/私网（未开启 banPrivate 时）/策略白名单永不封禁，
	// 手动 API 与 AI 处置两条路径都经过这里
	if ipProtected(ip, currentPolicy()) {
		return false, ip + " 在保护名单内（回环/面板/私网/白名单），未封禁"
	}
	msg, err := firewallRunner().AddBan(ip, secs)
	if err != nil {
		return false, err.Error()
	}
	return true, msg
}

func unbanIP(p map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()
	ip := str(p["ip"])
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false, "仅支持合法 IP 地址"
	}
	msg, err := firewallRunner().RemoveBan(parsed.String())
	if err != nil {
		return false, err.Error()
	}
	return true, msg
}

// str / intOf 是 agent 消息里常用的小工具（防御模块复用）。
func str(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func intOf(v any, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		if i, err := strconv.Atoi(n); err == nil {
			return i
		}
	}
	return def
}
