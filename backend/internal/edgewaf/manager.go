package edgewaf

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

type Manager struct {
	*Store
	mu  sync.Mutex
	cfg *pkg.Config
	ng  *nginx.Service
}

func New(cfg *pkg.Config, ng *nginx.Service) (*Manager, error) {
	s, err := Open(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	return &Manager{Store: s, cfg: cfg, ng: ng}, nil
}

type View struct {
	Health
	Config  Config                `json:"config"`
	History []Revision            `json:"history"`
	Sites   []nginx.SiteFileState `json:"sites"`
}

func (s *Store) current() (uint, Config, error) {
	var r Revision
	err := s.db.Where("published = ?", true).Last(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, Defaults(), nil
	}
	if err != nil {
		return 0, Config{}, err
	}
	var c Config
	err = json.Unmarshal(r.Data, &c)
	c.dropLegacyExceptions()
	return r.ID, c, err
}
func (s *Store) Version(id uint) (Config, error) {
	var r Revision
	var c Config
	if id == 0 {
		return Defaults(), nil
	}
	if err := s.db.Where("published = ?", true).First(&r, id).Error; err != nil {
		return c, ErrInvalid
	}
	err := json.Unmarshal(r.Data, &c)
	c.dropLegacyExceptions()
	return c, err
}

// 旧版本发布的 CRS 规则例外已不对应任何精确检测规则；保留会让下一次自动保存校验失败，
// 因此读取时丢弃，下一次发布自然清理。
func (c *Config) dropLegacyExceptions() {
	kept := make([]Exception, 0, len(c.Exceptions))
	for _, x := range c.Exceptions {
		if knownRule(x.Rule) {
			kept = append(kept, x)
		}
	}
	c.Exceptions = kept
}

func command(socket, cmd string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("unix", socket, 500*time.Millisecond)
	if err != nil {
		return "", ErrOffline
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err = fmt.Fprintln(conn, cmd); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	return strings.TrimSpace(line), err
}

// 发布前和切换后使用同一个握手，区分进程离线、配置不完整和规则编译失败。
func (m *Manager) warm(id uint) error {
	reply, err := command(m.cfg.WAFSocket, fmt.Sprintf("warm %d", id), 30*time.Second)
	if err != nil {
		return ErrOffline
	}
	switch reply {
	case "ok":
		return nil
	case "invalid":
		return ErrInvalid
	default:
		return ErrDeploy
	}
}

func (m *Manager) running() uint {
	if m.cfg.WAFSocket == "" {
		return 0
	}
	return uint(nginx.Probe(m.cfg.WAFSocket + ".probe").Current())
}
func (m *Manager) View() (View, error) {
	var v View
	var err error
	v.Revision, v.Config, err = m.current()
	if err != nil {
		return v, err
	}
	v.Sites = m.ng.ListSiteStates()
	if err = m.db.Select("id, created_at").Where("published = ?", true).Order("id desc").Limit(50).Find(&v.History).Error; err != nil {
		return v, err
	}
	v.Health = m.health(v.Revision, v.Config)
	return v, nil
}

var localPath = regexp.MustCompile(`^/[A-Za-z0-9_.\-/]+$`)

func render(c Config, id uint, socket, app string) (string, string, error) {
	if !localPath.MatchString(socket) || !localPath.MatchString(app) || len(socket) > 94 {
		return "", "", ErrInvalid
	}
	// 在读取请求体之前即确定是否检查和读取上限。慢上传不占用 worker 并发槽；
	// 即使 worker 不在线，也只对明确设置为阻断的路径返回 503。
	var b strings.Builder
	policy := func(name string) string {
		p := c.Profiles[name]
		return fmt.Sprintf("%s:%d", p.Mode, p.BodyKB*1024)
	}
	fmt.Fprintf(&b, "map $server_name $zjp_waf_site {\n    default %s;\n", policy(c.Default))
	var sites []string
	for site := range c.Sites {
		sites = append(sites, site)
	}
	sort.Strings(sites)
	for _, site := range sites {
		fmt.Fprintf(&b, "    %s %s;\n", site, policy(c.Sites[site]))
	}
	b.WriteString("}\n")
	b.WriteString("map \"$server_name:$request_method:$uri\" $zjp_waf_policy {\n    default $zjp_waf_site;\n")
	routes := append([]Route(nil), c.Routes...)
	sort.SliceStable(routes, func(i, j int) bool { return routes[i].rank() > routes[j].rank() })
	for _, r := range routes {
		method := r.Method
		if method == "" {
			method = "[^:]+"
		}
		fmt.Fprintf(&b, "    ~^%s:%s:%s %s;\n", regexp.QuoteMeta(r.Site), method, regexp.QuoteMeta(r.Prefix), policy(r.Profile))
	}
	b.WriteString("}\n")
	// 只在本地 Unix socket 查询当前 worker 版本，不使用面板的内存值冒充已生效。
	probe, err := nginx.Probe(socket + ".probe").Config(uint64(id))
	if err != nil {
		return "", "", err
	}
	b.WriteString(probe)
	inc := "# WAF off\n"
	if len(c.activeProfiles()) != 0 {
		inc = fmt.Sprintf("set $zjp_waf_revision %d;\nset $zjp_waf_socket '%s';\naccess_by_lua_file %s/waf/access.lua;\nlog_by_lua_file %s/waf/receipt.lua;\n", id, socket, app, app)
	}
	return b.String(), inc, nil
}

// Publish 预热 → Nginx 配置事务 → worker 版本探针 → 发布记录。回滚也发布新版本，保留历史。
func (m *Manager) Publish(expected uint, c Config) (uint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, _, err := m.current()
	if err != nil {
		return 0, err
	}
	if id != expected {
		return 0, ErrStale
	}
	if err = c.validate(); err != nil {
		return 0, err
	}
	if m.cfg.WAFSocket == "" || !m.ng.Available() {
		return 0, ErrOffline
	}
	data, err := json.Marshal(c)
	if err != nil {
		return 0, err
	}
	r := Revision{Data: data}
	if err = m.db.Create(&r).Error; err != nil {
		return 0, err
	}
	defer func() {
		// 如果回滚本身失败，保留候选行。下次启动可识别中断的发布并重建上一个版本。
		if !r.Published && !errors.Is(err, nginx.ErrRollback) {
			m.db.Delete(&r)
		}
	}()
	if len(c.activeProfiles()) != 0 {
		for _, file := range []string{"access.lua", "receipt.lua"} {
			if _, err = os.Stat(filepath.Join(m.cfg.AppDir, "waf", file)); err != nil {
				return 0, ErrOffline
			}
		}
		if err = m.warm(r.ID); err != nil {
			return 0, err
		}
	}
	conf, inc, err := render(c, r.ID, m.cfg.WAFSocket, m.cfg.AppDir)
	if err != nil {
		return 0, err
	}
	files := policyFiles(m.cfg.NginxPrefix)
	_, err = m.ng.ApplyProbedConfigChange(files.paths(), func() error {
		server, err := os.ReadFile(filepath.Join(m.cfg.NginxPrefix, nginx.SecurityIncludeRel))
		if err != nil || !strings.Contains(string(server), "edge-*.inc;") {
			return ErrDeploy
		}
		return files.write(conf, inc)
	}, func() error {
		// 等待重载期间进程也可能重启；不能只确认 nginx 已读到版本号。
		if len(c.activeProfiles()) != 0 {
			if err := m.warm(r.ID); err != nil {
				return err
			}
		}
		res := m.db.Model(&Revision{}).Where("id = ? AND published = ?", r.ID, false).Update("published", true)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrStale
		}
		return nil
	}, nginx.Probe(m.cfg.WAFSocket+".probe"), uint64(r.ID))
	if err != nil {
		return 0, errors.Join(ErrDeploy, err)
	}
	r.Published = true
	return r.ID, nil
}
