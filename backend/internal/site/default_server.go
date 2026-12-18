package site

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"zjpanel/backend/internal/pkg"
)

// catchAllMarker 标识 ZJPanel 托管的 catch-all 默认站点配置（conf.d/default.conf）。
// 带此标记（或旧版默认首页标记）的文件允许启动时对账覆盖；用户自己改过的 default.conf 不动。
const catchAllMarker = "# ZJPanel 默认站点（catch-all）：未匹配的域名直接拦截"

// legacyDefaultConfMarker 旧版 deploy/nginx-defaults/conf.d/default.conf 的首行注释：
// 旧版这里是「返回默认首页」，升级后面板启动时替换为拦截配置。
const legacyDefaultConfMarker = "# ZJPanel 默认站点（catch-all）：未匹配的域名返回默认首页"

// GenerateCatchAllConf 生成未知域名拦截的默认 server 配置。
//   - 80：未匹配任何站点 server_name 的请求返回 444（直接断开，不回落到第一个站点）
//   - 443：TLS 握手阶段用 ssl_reject_handshake 拒绝，未知 SNI 拿不到任何站点的证书与内容
//
// 两个端口按需生成：已有其它配置声明了该端口的 default_server 时跳过该块，避免 nginx -t 报
// 「duplicate default server」把整个面板的 reload 搞挂。
func GenerateCatchAllConf(denyHTTP, denyHTTPS bool) string {
	var b strings.Builder
	b.WriteString(catchAllMarker + "\n")
	b.WriteString("# 未匹配任何站点域名的请求在这里被拦截，不回落到第一个站点。\n")
	b.WriteString("# 需要放行泛域名请新建站点并把域名写成 *.example.com，不要直接修改本文件。\n")
	if denyHTTP {
		b.WriteString(`
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;
    return 444;
}
`)
	}
	if denyHTTPS {
		b.WriteString(`
server {
    listen 443 ssl default_server;
    listen [::]:443 ssl default_server;
    server_name _;
    ssl_reject_handshake on;
}
`)
	}
	return b.String()
}

var listenLineRe = regexp.MustCompile(`(?m)^\s*listen\s+([^;]+);`)

// listenPort 从 listen 参数第一段里取端口：
// listen 443 ssl / listen [::]:443 ssl / listen 127.0.0.1:8443 ...；unix 套接字返回空。
func listenPort(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" || strings.HasPrefix(addr, "unix:") {
		return ""
	}
	if _, err := strconv.Atoi(addr); err == nil {
		return addr
	}
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		p := addr[i+1:]
		if _, err := strconv.Atoi(p); err == nil {
			return p
		}
	}
	return ""
}

// claimsDefaultServer 判断一份 nginx 配置是否声明了 80/443 上的 default_server。
// 保守口径：只看端口号 80/443、不区分监听地址；命中即让出该端口的兜底权。
func claimsDefaultServer(content string) (port80, port443 bool) {
	for _, m := range listenLineRe.FindAllStringSubmatch(content, -1) {
		args := m[1]
		if !strings.Contains(args, "default_server") {
			continue
		}
		fields := strings.Fields(args)
		if len(fields) == 0 {
			continue
		}
		switch listenPort(fields[0]) {
		case "80":
			port80 = true
		case "443":
			port443 = true
		}
	}
	return
}

// otherServerConfFiles 列出除 conf.d/default.conf 之外会被 nginx 加载的配置：
// 主配置 nginx.conf、conf.d/*.conf、sites-enabled/*。只看已启用的文件，避免被停用站点误伤。
func otherServerConfFiles(cfg *pkg.Config) []string {
	var files []string
	add := func(p string) {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			files = append(files, p)
		}
	}
	add(filepath.Join(cfg.NginxPrefix, "nginx.conf"))
	for _, dir := range []string{
		filepath.Join(cfg.NginxPrefix, "conf.d"),
		filepath.Join(cfg.NginxPrefix, "sites-enabled"),
	} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || name == "default.conf" {
				continue
			}
			add(filepath.Join(dir, name))
		}
	}
	return files
}

// PlanCatchAll 计算 conf.d/default.conf 需要写成的未知域名拦截配置。
// changed=false 表示无需改动：文件已是最新、用户自定义过，或没有可兜底的端口。
func PlanCatchAll(cfg *pkg.Config) (content string, changed bool) {
	target := filepath.Join(cfg.NginxPrefix, "conf.d", "default.conf")

	old, err := os.ReadFile(target)
	exists := err == nil
	if exists {
		s := string(old)
		if !strings.Contains(s, catchAllMarker) && !strings.Contains(s, legacyDefaultConfMarker) {
			slog.Info("conf.d/default.conf 不是面板托管的默认站点配置，跳过未知域名拦截同步")
			return s, false
		}
	}

	claim80, claim443 := false, false
	for _, p := range otherServerConfFiles(cfg) {
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		h, hs := claimsDefaultServer(string(b))
		if h && !claim80 {
			slog.Warn("已有 nginx 配置在 80 端口声明 default_server，未知域名拦截跳过该端口", "file", p)
		}
		if hs && !claim443 {
			slog.Warn("已有 nginx 配置在 443 端口声明 default_server，未知域名拦截跳过该端口", "file", p)
		}
		claim80 = claim80 || h
		claim443 = claim443 || hs
	}

	next := GenerateCatchAllConf(!claim80, !claim443)
	if exists && string(old) == next {
		return next, false
	}
	if !exists && claim80 && claim443 {
		// 两个端口都被别的配置兜底：没有可写的 server 块，不创建空文件。
		return "", false
	}
	return next, true
}
