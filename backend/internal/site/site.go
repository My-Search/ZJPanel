package site

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

// Service 站点管理：DB 元数据 + sites-available conf 生成落盘 + symlink 状态切换 + 维护页。

type Service struct {
	changeMu sync.Mutex // 从读取站点元数据到配置和数据库提交，避免并发编辑基于过期记录生成配置。
	cfg      *pkg.Config
	db       *gorm.DB
	ng       *nginx.Service
	// OnChange 站点变更钩子（create/update/delete/state 后调用；boot 装配为
	// compose 声明文件同步——面板侧变化自动写回 zjpanel.json）。
	OnChange func(site *model.Site)
	// honeypotEnabled 蜜罐 HTTP 诱饵是否开启；仅开启时为业务站点注入独立 include。
	honeypotEnabled func() bool
}

func (s *Service) SetHoneypotEnabled(fn func() bool) {
	s.honeypotEnabled = fn
}

func New(cfg *pkg.Config, db *gorm.DB, ng *nginx.Service) *Service {
	return &Service{cfg: cfg, db: db, ng: ng}
}

func (s *Service) notifyChange(site *model.Site) {
	if s.OnChange != nil {
		func() {
			defer func() { _ = recover() }()
			s.OnChange(site)
		}()
	}
}

// SSLDir 站点证书约定目录：/etc/nginx/ssl/<domain>/（证书部署目标写入这里）
func (s *Service) SSLDir(domain string) string {
	return filepath.Join(s.cfg.NginxPrefix, "ssl", domain)
}

func (s *Service) SSLCertPath(domain string) string {
	return filepath.Join(s.SSLDir(domain), "fullchain.pem")
}
func (s *Service) SSLKeyPath(domain string) string {
	return filepath.Join(s.SSLDir(domain), "privkey.pem")
}

// resolveSSLPaths 站点 SSL 证书路径解析：手动指定（成对填写）优先，否则回退约定目录。
func (s *Service) resolveSSLPaths(domain, certPath, keyPath string) (string, string) {
	if certPath != "" && keyPath != "" {
		return certPath, keyPath
	}
	return s.SSLCertPath(domain), s.SSLKeyPath(domain)
}

// ---- conf 生成 ----

func (s *Service) challengeBlock() string {
	return fmt.Sprintf(`    location /.well-known/acme-challenge/ {
        proxy_pass http://127.0.0.1:%d;
        proxy_set_header Host $host;
    }`, s.cfg.ChallengePort)
}

func (s *Service) headersBlock(upstream string) string {
	// 反代到面板自身时，终端与主机间文件传输都是长连接流式数据面：
	// 默认 proxy_request_buffering on 会把整个请求体先落到 client_body_temp_path，
	// 容器内该目录在可写层（= 宿主机磁盘），大文件传输等于白占一份空间；
	// 全局 client_max_body_size 512m 还会把大文件直接截成 413。
	// 所以这类站点关掉双向缓冲、放开体积上限，并把超时拉长到能覆盖大文件传输。
	panel := s.isPanelUpstream(upstream)
	readTimeout, sendTimeout := "300s", "300s"
	extra := ""
	if panel {
		readTimeout, sendTimeout = "3600s", "3600s"
		extra = `
        # 面板自身流式数据面：禁止缓冲（否则上传会落盘到 client_body_temp_path）
        proxy_request_buffering off;
        proxy_buffering off;
        client_max_body_size 0;`
	}
	return fmt.Sprintf(`        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout %s;
        proxy_send_timeout %s;%s`, readTimeout, sendTimeout, extra)
}

// IsPanelUpstream 判断反代目标是否指向面板自己（本机地址 + 面板端口）。
// upstream 允许带路径前缀（如 127.0.0.1:9000/api），这里先剥掉再解析。
// 本机地址除回环外还包含本机网卡地址（如 Docker 桥接网关 172.17.0.1），
// 容器 host 网络部署时面板反代站点常写成网关地址，只认回环会漏判。
func IsPanelUpstream(upstream string, panelPort int) bool {
	hp := upstream
	if i := strings.Index(hp, "/"); i >= 0 {
		hp = hp[:i]
	}
	host, port, err := net.SplitHostPort(hp)
	if err != nil {
		return false
	}
	if port != strconv.Itoa(panelPort) {
		return false
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	local, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range local {
		switch v := addr.(type) {
		case *net.IPNet:
			if v.IP.Equal(ip) {
				return true
			}
		case *net.IPAddr:
			if v.IP.Equal(ip) {
				return true
			}
		}
	}
	return false
}

func (s *Service) isPanelUpstream(upstream string) bool {
	return IsPanelUpstream(upstream, s.cfg.Port)
}

// RefreshPanelProxyConfs 按当前模板重写「反代到面板自身」的站点 conf（仅非高级模式）。
// 模板升级（例如新增流式数据面指令）后，老站点 conf 不会自动跟着变，
// 这里在启动时对账一次，避免用户必须手动重新保存站点才能生效。
func (s *Service) RefreshPanelProxyConfs() []string {
	var sites []model.Site
	if err := s.db.Where("type = ? AND advanced = ?", "proxy", false).Find(&sites).Error; err != nil {
		slog.Warn("读取站点列表失败，跳过面板反代 conf 刷新", "err", err)
		return nil
	}
	var changed []string
	for i := range sites {
		st := &sites[i]
		if !s.isPanelUpstream(st.Upstream) {
			continue
		}
		content := s.generateForSite(st)
		path := s.ng.AvailablePath(st.Domain)
		old, err := os.ReadFile(path)
		if err == nil && string(old) == content {
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			slog.Warn("刷新面板反代站点 conf 失败", "domain", st.Domain, "err", err)
			continue
		}
		changed = append(changed, st.Domain)
	}
	return changed
}

// GenerateProxyConf 生成反代站点 conf；ssl=true 时生成 443 server（80 跳转）。
// certPath/keyPath 为站点手动指定的证书路径，空则用约定目录。
func (s *Service) GenerateProxyConf(domain, upstream string, ssl bool, certPath, keyPath string) string {
	var b strings.Builder
	if !ssl {
		b.WriteString(fmt.Sprintf(`server {
    listen 80;
    listen [::]:80;
    server_name %s;
    access_log %s/%s.access.log zjp;
    error_log  %s/%s.error.log;

%s

    location / {
        proxy_pass http://%s;
%s
    }
}
`, domain, s.cfg.NginxLogsDir, domain, s.cfg.NginxLogsDir, domain, s.challengeBlock(), upstream, s.headersBlock(upstream)))
		return b.String()
	}
	cert, key := s.resolveSSLPaths(domain, certPath, keyPath)
	fmt.Fprintf(&b, `server {
    listen 80;
    listen [::]:80;
    server_name %s;
    access_log %s/%s.access.log zjp;
    error_log  %s/%s.error.log;

%s

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %s;
    access_log %s/%s.access.log zjp;
    error_log  %s/%s.error.log;

    ssl_certificate     %s;
    ssl_certificate_key %s;
    ssl_protocols TLSv1.2 TLSv1.3;

    location / {
        proxy_pass http://%s;
%s
    }
}
`, domain, s.cfg.NginxLogsDir, domain, s.cfg.NginxLogsDir, domain, s.challengeBlock(),
		domain, s.cfg.NginxLogsDir, domain, s.cfg.NginxLogsDir, domain, cert, key, upstream, s.headersBlock(upstream))
	return b.String()
}

// GenerateStaticConf 静态站点 conf（error_page 指向自定义默认页）。
// certPath/keyPath 为站点手动指定的证书路径，空则用约定目录。
func (s *Service) GenerateStaticConf(domain, root string, ssl bool, certPath, keyPath string) string {
	var b strings.Builder
	if !ssl {
		fmt.Fprintf(&b, `server {
    listen 80;
    listen [::]:80;
    server_name %s;
    access_log %s/%s.access.log zjp;
    error_log  %s/%s.error.log;

%s

    root %s;
    index index.html;

    location / {
        try_files $uri $uri/ =404;
    }

    error_page 404 /404.html;
    error_page 500 502 503 504 /50x.html;
    location = /404.html { root %s; }
    location = /50x.html { root %s; }
}
`, domain, s.cfg.NginxLogsDir, domain, s.cfg.NginxLogsDir, domain, s.challengeBlock(), root, s.cfg.NginxHTMLDir, s.cfg.NginxHTMLDir)
		return b.String()
	}
	cert, key := s.resolveSSLPaths(domain, certPath, keyPath)
	fmt.Fprintf(&b, `server {
    listen 80;
    listen [::]:80;
    server_name %s;
    access_log %s/%s.access.log zjp;
    error_log  %s/%s.error.log;

%s

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %s;
    access_log %s/%s.access.log zjp;
    error_log  %s/%s.error.log;

    ssl_certificate     %s;
    ssl_certificate_key %s;
    ssl_protocols TLSv1.2 TLSv1.3;

    root %s;
    index index.html;

    location / {
        try_files $uri $uri/ =404;
    }

    error_page 404 /404.html;
    error_page 500 502 503 504 /50x.html;
    location = /404.html { root %s; }
    location = /50x.html { root %s; }
}
`, domain, s.cfg.NginxLogsDir, domain, s.cfg.NginxLogsDir, domain, s.challengeBlock(),
		domain, s.cfg.NginxLogsDir, domain, s.cfg.NginxLogsDir, domain, cert, key, root, s.cfg.NginxHTMLDir, s.cfg.NginxHTMLDir)
	return b.String()
}

// GenerateMaintenanceConf 维护态专用 conf：全部请求代理到面板维护页渲染器。
// certPath/keyPath 为站点手动指定的证书路径，空则用约定目录。
func (s *Service) GenerateMaintenanceConf(domain string, ssl bool, certPath, keyPath string) string {
	serverBlock := func(listenLine, extra string) string {
		return fmt.Sprintf(`    listen %s;
    server_name %s;

%s
%s
    location / {
        proxy_pass http://127.0.0.1:%d/_maintenance/%s;
        proxy_set_header Host $host;
        proxy_set_header X-Maintenance-Domain %s;
    }
}
`, listenLine, domain, s.challengeBlock(), extra, s.cfg.Port, domain, domain)
	}
	if !ssl {
		// serverBlock 自带闭合 "}"，此处补 "server {" 开头（原实现多补了一个 "}" 导致 nginx -t 失败）
		return "server {\n" + serverBlock("80;\n    listen [::]:80", "")
	}
	cert, key := s.resolveSSLPaths(domain, certPath, keyPath)
	sslExtra := fmt.Sprintf(`    ssl_certificate     %s;
    ssl_certificate_key %s;
    ssl_protocols TLSv1.2 TLSv1.3;`, cert, key)
	var b strings.Builder
	fmt.Fprintf(&b, `server {
    listen 80;
    listen [::]:80;
    server_name %s;

%s

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
%s
`, domain, s.challengeBlock(), serverBlock("443 ssl;\n    listen [::]:443 ssl", sslExtra))
	return b.String()
}

// ---- CRUD ----

type SaveReq struct {
	Domain           string `json:"domain"`
	Type             string `json:"type"` // proxy | static
	Upstream         string `json:"upstream"`
	Root             string `json:"root"`
	SSL              bool   `json:"ssl"`
	SSLCertPath      string `json:"sslCertPath"`   // 手动指定证书文件路径（与 SSLKeyPath 成对填写才生效）
	SSLKeyPath       string `json:"sslKeyPath"`    // 手动指定私钥文件路径
	SSLCertInfoID    *uint  `json:"sslCertInfoId"` // 从证书仓库选择：保存时一次性复制到站点约定 SSL 目录，不落库
	MaintenanceHTML  string `json:"maintenanceHtml"`
	Remark           string `json:"remark"`
	ComposeProjectID *uint  `json:"composeProjectId"`
	// 站点所属 compose 文件（空 = 项目一级文件）。仅 compose 导入路径写入，普通编辑不传即保留。
	ComposeFile string `json:"composeFile"`
}

var upstreamRe = regexp.MustCompile(`^[a-zA-Z0-9._:\[\]-]+(:[0-9]{1,5})?(/[a-zA-Z0-9._/-]*)?$`)

// ValidateDomain 校验站点域名（严禁路径穿越、空白或 nginx 配置元字符）。
func ValidateDomain(d string) error {
	if d == "" || len(d) > 253 || !strings.Contains(d, ".") {
		return fmt.Errorf("非法域名: %s", d)
	}
	if err := nginx.ValidateName(d); err != nil {
		return fmt.Errorf("非法域名: %s", d)
	}
	if strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") || strings.HasPrefix(d, "-") || strings.HasSuffix(d, "-") {
		return fmt.Errorf("非法域名: %s", d)
	}
	return nil
}

// ValidateUpstream 校验反代目标（host:port 或带路径前缀，严禁分号/花括号/换行等指令注入字符）。
func ValidateUpstream(u string) error {
	if u == "" || len(u) > 255 || !upstreamRe.MatchString(u) || strings.Contains(u, "..") {
		return fmt.Errorf("非法反代目标: %s", u)
	}
	return nil
}

// ValidateRoot 校验静态站点根目录（严禁分号/花括号/引号/变量/换行/路径回退）。
func ValidateRoot(r string) error {
	if r == "" {
		return nil
	}
	if len(r) > 255 || strings.ContainsAny(r, ";{}\"'$\r\n\t\x00") || strings.Contains(r, "..") {
		return fmt.Errorf("非法静态目录: %s", r)
	}
	return nil
}

func validateDomain(d string) error { return ValidateDomain(d) }

// applySSLSource 处理站点证书来源（Create/Update 共用），按 SaveReq 更新 site 的 SSL 证书字段：
//   - SSLCertInfoID 非空（从证书仓库选择）：复制该证书到站点约定 SSL 目录并清空手动路径。
//     同域名证书续期时部署目标会覆盖同一目录，续期自动更新；跨域名为一次性复制。
//   - 手动路径非空：成对校验并检查文件存在，避免 nginx -t 失败后难以排查。
//   - 两者都空或 SSL 关闭：清空手动路径，走约定目录。
func (s *Service) applySSLSource(site *model.Site, req SaveReq) error {
	if !site.SSL {
		site.SSLCertPath, site.SSLKeyPath = "", ""
		return nil
	}
	if req.SSLCertInfoID != nil {
		if err := s.deployRepoCert(*req.SSLCertInfoID, site.Domain); err != nil {
			return err
		}
		site.SSLCertPath, site.SSLKeyPath = "", ""
		return nil
	}
	certPath, keyPath := strings.TrimSpace(req.SSLCertPath), strings.TrimSpace(req.SSLKeyPath)
	if certPath == "" && keyPath == "" {
		site.SSLCertPath, site.SSLKeyPath = "", ""
		return nil
	}
	if certPath == "" || keyPath == "" {
		return fmt.Errorf("手动指定证书时，证书与私钥路径必须成对填写")
	}
	for _, p := range []string{certPath, keyPath} {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("证书文件不存在或不可读: %s", p)
		}
	}
	site.SSLCertPath, site.SSLKeyPath = certPath, keyPath
	return nil
}

// deployRepoCert 把证书仓库里的一份证书复制到站点约定 SSL 目录。
func (s *Service) deployRepoCert(certInfoID uint, domain string) error {
	var info model.CertInfo
	if err := s.db.First(&info, certInfoID).Error; err != nil {
		return fmt.Errorf("证书仓库中不存在该证书 #%d", certInfoID)
	}
	return s.copyCertificate(domain, info.CertPath, info.KeyPath)
}

func (s *Service) copyCertificate(domain, certPath, keyPath string) error {
	certData, err := os.ReadFile(certPath)
	if err != nil {
		return fmt.Errorf("证书文件读取失败: %w", err)
	}
	keyData, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("私钥文件读取失败: %w", err)
	}
	if err := os.MkdirAll(s.SSLDir(domain), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(s.SSLCertPath(domain), certData, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(s.SSLKeyPath(domain), keyData, 0o600); err != nil {
		return err
	}
	return nil
}

// Create 新建站点：写 conf → 启用 → nginx -t → reload，失败整体回退。
func (s *Service) Create(req SaveReq) (*model.Site, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	if err := ValidateDomain(req.Domain); err != nil {
		return nil, err
	}
	if req.Type == "" {
		req.Type = "proxy"
	}
	if req.Type != "proxy" && req.Type != "static" {
		return nil, fmt.Errorf("未知站点类型: %s", req.Type)
	}
	var cnt int64
	if err := s.db.Model(&model.Site{}).Where("domain = ?", req.Domain).Count(&cnt).Error; err != nil {
		return nil, err
	}
	if cnt > 0 {
		return nil, fmt.Errorf("站点已存在: %s", req.Domain)
	}
	if req.Type == "proxy" {
		if req.Upstream == "" {
			return nil, fmt.Errorf("反代目标不能为空")
		}
		if err := ValidateUpstream(req.Upstream); err != nil {
			return nil, err
		}
	}
	if req.Type == "static" {
		if err := ValidateRoot(req.Root); err != nil {
			return nil, err
		}
		if req.Root == "" {
			req.Root = filepath.Join(s.cfg.NginxHTMLDir, "sites", req.Domain)
			_ = os.MkdirAll(req.Root, 0o755)
		}
	}
	site := &model.Site{
		Domain: req.Domain, Type: req.Type, Upstream: req.Upstream, Root: req.Root,
		SSL: req.SSL, MaintenanceHTML: req.MaintenanceHTML, Remark: req.Remark,
		ComposeProjectID: req.ComposeProjectID, ComposeFile: req.ComposeFile,
	}
	err := s.applyChange(site, req.mayCopySSL(), func() error {
		if err := s.prepareSSL(site, req); err != nil {
			return err
		}
		if err := s.writeSiteConf(site); err != nil {
			return err
		}
		return s.ng.EnableSite(site.Domain)
	}, func() error { return s.db.Create(site).Error })
	if err != nil {
		return nil, err
	}
	s.notifyChange(site)
	return site, nil
}

// applyChange 只记录本次可能写入的站点文件，不读取手工指定的外部证书。
func (s *Service) applyChange(site *model.Site, withSSL bool, write, commit func() error) error {
	domain := site.Domain
	if err := nginx.ValidateName(domain); err != nil {
		return err
	}
	paths := []string{s.ng.AvailablePath(domain), s.ng.EnabledPath(domain), s.ng.MaintenancePath(domain)}
	if withSSL {
		paths = append(paths, s.SSLCertPath(domain), s.SSLKeyPath(domain))
	}
	_, err := s.ng.ApplyConfigChange(paths, write, commit)
	return err
}

func (req SaveReq) mayCopySSL() bool {
	return req.SSL && (req.SSLCertInfoID != nil || (strings.TrimSpace(req.SSLCertPath) == "" && strings.TrimSpace(req.SSLKeyPath) == ""))
}

func (s *Service) prepareSSL(site *model.Site, req SaveReq) error {
	if err := s.applySSLSource(site, req); err != nil {
		return err
	}
	if site.SSL && site.SSLCertPath == "" && !site.Advanced {
		return s.ensureSiteSSL(site)
	}
	return nil
}

// Windows 等不能创建符号链接的环境，启用项是配置副本，更新后也要同步。
func (s *Service) syncEnabledCopy(domain string) error {
	path := s.ng.EnabledPath(domain)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	b, err := os.ReadFile(s.ng.AvailablePath(domain))
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// writeSiteConf 按 site 高级模式/生成模式落盘 conf。
func (s *Service) writeSiteConf(site *model.Site) error {
	if site.Advanced {
		// 高级模式：conf 以文件为准，不覆盖
		if _, err := os.Stat(s.ng.AvailablePath(site.Domain)); err == nil {
			return nil
		}
	}
	content := s.generateForSite(site)
	if err := os.WriteFile(s.ng.AvailablePath(site.Domain), []byte(content), 0o644); err != nil {
		return err
	}
	// 维护开启时同步维护 conf
	if site.Maintenance {
		return s.WriteMaintenanceConf(site)
	}
	return s.syncEnabledCopy(site.Domain)
}

// ensureSiteSSL 站点开启 SSL 时，证书目录缺失则从匹配的泛域名证书目录回退复制。
// 约定：泛域名证书部署在 /etc/nginx/ssl/<主域>/，站点引用 /etc/nginx/ssl/<站点域名>/。
func (s *Service) ensureSiteSSL(site *model.Site) error {
	certPath := s.SSLCertPath(site.Domain)
	if _, err := os.Stat(certPath); err == nil {
		return nil // 已有证书
	}
	labels := strings.Split(site.Domain, ".")
	for i := 1; i < len(labels)-1; i++ {
		wildDir := filepath.Join(s.cfg.NginxPrefix, "ssl", strings.Join(labels[i:], "."))
		ci, err1 := os.Stat(filepath.Join(wildDir, "fullchain.pem"))
		ki, err2 := os.Stat(filepath.Join(wildDir, "privkey.pem"))
		if err1 == nil && err2 == nil && !ci.IsDir() && !ki.IsDir() {
			return s.copyCertificate(site.Domain, filepath.Join(wildDir, "fullchain.pem"), filepath.Join(wildDir, "privkey.pem"))
		}
	}
	return nil
}

func (s *Service) isPanelSite(site *model.Site) bool {
	return site != nil && site.Type == "proxy" && s.isPanelUpstream(site.Upstream)
}

func (s *Service) ensureSecurityInclude(content string, panel bool) string {
	if panel {
		return nginx.EnsurePanelSecurityInclude(content, s.cfg.NginxPrefix)
	}
	content = nginx.EnsureSecurityInclude(content, s.cfg.NginxPrefix)
	if s.honeypotEnabled != nil && s.honeypotEnabled() {
		return nginx.EnsureHoneypotInclude(content, s.cfg.NginxPrefix)
	}
	return nginx.RemoveHoneypotInclude(content, s.cfg.NginxPrefix)
}

// RefreshPanelSecurityInclude 把反代到面板自身的站点（含高级模式手写 conf）切换到
// 不含 Edge WAF 的管理面安全片段，避免策略误判把面板 API 一起拦截导致无法自救。
func (s *Service) RefreshPanelSecurityInclude() []string {
	var sites []model.Site
	if err := s.db.Where("type = ?", "proxy").Find(&sites).Error; err != nil {
		slog.Warn("读取站点列表失败，跳过管理面安全片段刷新", "err", err)
		return nil
	}
	var changed []string
	for i := range sites {
		st := &sites[i]
		if !s.isPanelUpstream(st.Upstream) {
			continue
		}
		paths := []string{s.ng.AvailablePath(st.Domain)}
		if _, err := os.Stat(s.ng.MaintenancePath(st.Domain)); err == nil {
			paths = append(paths, s.ng.MaintenancePath(st.Domain))
		}
		updated := false
		for _, path := range paths {
			old, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			content := string(old)
			next := nginx.EnsurePanelSecurityInclude(content, s.cfg.NginxPrefix)
			if next == content {
				continue
			}
			if err := os.WriteFile(path, []byte(next), 0o644); err != nil {
				slog.Warn("刷新管理面安全片段失败", "domain", st.Domain, "path", path, "err", err)
				continue
			}
			updated = true
		}
		if updated {
			if err := s.syncEnabledCopy(st.Domain); err != nil {
				slog.Warn("同步管理面启用配置失败", "domain", st.Domain, "err", err)
			}
			changed = append(changed, st.Domain)
		}
	}
	return changed
}

func (s *Service) generateForSite(site *model.Site) string {
	var content string
	if site.Type == "static" {
		content = s.GenerateStaticConf(site.Domain, site.Root, site.SSL, site.SSLCertPath, site.SSLKeyPath)
	} else {
		content = s.GenerateProxyConf(site.Domain, site.Upstream, site.SSL, site.SSLCertPath, site.SSLKeyPath)
	}
	// 注入安全策略 include（国家/IP 封禁 + CC 限速由安全中心统一渲染，站点只引用；
	// 面板自身管理站点使用不含 Edge WAF 的片段）。
	return s.ensureSecurityInclude(content, s.isPanelSite(site))
}

// Update 修改站点：非高级模式重新生成 conf；高级模式仅更新元数据。
func (s *Service) Update(id uint, req SaveReq) (*model.Site, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		return nil, fmt.Errorf("站点不存在")
	}
	if err := ValidateDomain(site.Domain); err != nil {
		return nil, err
	}
	if req.Type == "" {
		req.Type = site.Type
	}
	if req.Type != "proxy" && req.Type != "static" {
		return nil, fmt.Errorf("未知站点类型: %s", req.Type)
	}
	if req.Type == "proxy" {
		if err := ValidateUpstream(req.Upstream); err != nil {
			return nil, err
		}
	} else {
		if err := ValidateRoot(req.Root); err != nil {
			return nil, err
		}
	}
	site.Type = req.Type
	site.Upstream = req.Upstream
	site.Root = req.Root
	site.SSL = req.SSL
	site.MaintenanceHTML = req.MaintenanceHTML
	site.Remark = req.Remark
	if req.ComposeProjectID != nil {
		site.ComposeProjectID = req.ComposeProjectID
	}
	// 普通站点编辑不回填该字段：不传即保留原归属（与 composeProjectId 一致）。
	if req.ComposeFile != "" {
		site.ComposeFile = req.ComposeFile
	}
	err := s.applyChange(&site, req.mayCopySSL(), func() error {
		if err := s.prepareSSL(&site, req); err != nil {
			return err
		}
		if site.Advanced {
			return nil
		}
		return s.writeSiteConf(&site)
	}, func() error {
		// 只更新本次可编辑字段，不覆盖等待 nginx 期间站点探测写入的状态。
		return s.db.Model(&site).Select("Type", "Upstream", "Root", "SSL", "SSLCertPath", "SSLKeyPath",
			"MaintenanceHTML", "Remark", "ComposeProjectID", "ComposeFile").Updates(&site).Error
	})
	if err != nil {
		return nil, err
	}
	s.notifyChange(&site)
	return &site, nil
}

// Delete 删除站点：下线 + 删 conf + 删记录。
func (s *Service) Delete(id uint) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		return fmt.Errorf("站点不存在")
	}
	err := s.applyChange(&site, false, func() error {
		if err := s.ng.DisableSite(site.Domain); err != nil {
			return err
		}
		err := os.Remove(s.ng.AvailablePath(site.Domain))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}, func() error {
		return s.db.Transaction(func(tx *gorm.DB) error {
			for _, record := range []any{&model.SiteCheckConfig{}, &model.SiteCheckState{}, &model.SiteCheckSample{}} {
				if err := tx.Where("site_id = ?", id).Delete(record).Error; err != nil {
					return err
				}
			}
			return tx.Delete(&site).Error
		})
	})
	if err != nil {
		return err
	}
	s.notifyChange(&site)
	return nil
}

// SetState 切换站点状态（enable/disable/maintenance）
func (s *Service) SetState(id uint, state string) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		return fmt.Errorf("站点不存在")
	}
	site.Maintenance = state == "maintenance"
	err := s.applyChange(&site, false, func() error {
		switch state {
		case "enable":
			return s.ng.EnableSite(site.Domain)
		case "disable":
			return s.ng.DisableSite(site.Domain)
		case "maintenance":
			if err := s.WriteMaintenanceConf(&site); err != nil {
				return err
			}
			return s.ng.SetMaintenance(site.Domain, true)
		default:
			return fmt.Errorf("未知状态: %s", state)
		}
	}, func() error { return s.db.Model(&site).Update("maintenance", site.Maintenance).Error })
	if err != nil {
		return err
	}
	s.notifyChange(&site)
	return nil
}

// WriteMaintenanceConf 渲染维护 conf 并落盘。
// 维护态同样要注入安全策略 include：被攻击打进维护页后，封禁/CC 规则不能失效。
func (s *Service) WriteMaintenanceConf(site *model.Site) error {
	content := s.GenerateMaintenanceConf(site.Domain, site.SSL, site.SSLCertPath, site.SSLKeyPath)
	content = s.ensureSecurityInclude(content, s.isPanelSite(site))
	return os.WriteFile(s.ng.MaintenancePath(site.Domain), []byte(content), 0o644)
}

// GetConf 读取站点 conf 原文（高级编辑用）。
func (s *Service) GetConf(id uint) (string, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		return "", fmt.Errorf("站点不存在")
	}
	b, err := os.ReadFile(s.ng.AvailablePath(site.Domain))
	if err != nil {
		if site.Advanced {
			return "", err
		}
		// 文件缺失时重新生成
		content := s.generateForSite(&site)
		return content, os.WriteFile(s.ng.AvailablePath(site.Domain), []byte(content), 0o644)
	}
	return string(b), nil
}

// SaveConf 高级模式保存 conf：写文件 → 测试 → reload（失败回滚）。
// 保存前补一次安全策略 include，避免用户手改 conf 时删掉它导致封禁对本站完全失效。
func (s *Service) SaveConf(id uint, content string) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		return fmt.Errorf("站点不存在")
	}
	return s.saveConfLocked(&site, s.ensureSecurityInclude(content, s.isPanelSite(&site)), true)
}

func (s *Service) saveConfLocked(site *model.Site, content string, advanced bool) error {
	return s.applyChange(site, false, func() error {
		if err := s.ng.WriteFile("nginx", "sites-available/"+site.Domain+".conf", content); err != nil {
			return err
		}
		return s.syncEnabledCopy(site.Domain)
	}, func() error { return s.db.Model(site).Update("advanced", advanced).Error })
}

// SetAdvanced 切换高级模式；退出高级模式时按元数据重新生成 conf。
func (s *Service) SetAdvanced(id uint, advanced bool) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		return err
	}
	site.Advanced = advanced
	commit := func() error { return s.db.Model(&site).Update("advanced", advanced).Error }
	if advanced {
		return commit()
	}
	return s.applyChange(&site, false, func() error { return s.writeSiteConf(&site) }, commit)
}

// ReloadNginx 供 compose 等模块更新 conf 后统一重载。
func (s *Service) ReloadNginx() (string, error) { return s.ng.Reload() }

// GenerateFor 导出 conf 生成（compose 声明同步用）。
func (s *Service) GenerateFor(site model.Site) string { return s.generateForSite(&site) }

// List 全部站点。
func (s *Service) List() ([]model.Site, error) {
	var sites []model.Site
	err := s.db.Order("id").Find(&sites).Error
	return sites, err
}
