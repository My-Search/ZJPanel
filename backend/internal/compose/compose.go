package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/ws"
)

// Service docker-compose 目录扫描与「导入为网站」：
// 扫描 ComposeRoot 下含 docker-compose.yml 的一级目录，解析服务与发布端口；
// 导入时生成反代站点并持久化映射（项目目录保持原位，重扫描可再同步）。

type Service struct {
	cfg    *pkg.Config
	db     *gorm.DB
	site   *site.Service
	hub    *ws.Hub
	jobsMu sync.Mutex
	jobs   map[string]*ActionJob // 项目+文件最近一次操作任务（jobs.go）
	// containerPorts 运行中容器的发布端口来源（boot 注入 docker 服务；关联已有网站时判疑似）。
	containerPorts func() ([]ContainerPort, error)
	// containerStatus 应用下全部容器（含已停止）的状态来源（boot 注入 docker 服务；「一切安好」按它判定停用）。
	containerStatus func() ([]ContainerStatus, error)
}

func New(cfg *pkg.Config, db *gorm.DB, siteSvc *site.Service, hub *ws.Hub) *Service {
	return &Service{cfg: cfg, db: db, site: siteSvc, hub: hub, jobs: map[string]*ActionJob{}}
}

// ContainerStatus 应用容器当前状态（由 boot 从 docker 服务适配注入；compose 包不直接依赖 docker）。
type ContainerStatus struct {
	Project string // com.docker.compose.project 标签
	Dir     string // com.docker.compose.project.working_dir 标签
	Name    string
	State   string // running / paused / restarting / exited / created / dead ...
}

// SetContainerStatusProvider 注入应用容器状态来源（boot 装配 docker 服务后调用）。
func (s *Service) SetContainerStatusProvider(f func() ([]ContainerStatus, error)) {
	s.containerStatus = f
}

type ServiceInfo struct {
	Name          string   `json:"name"`
	Image         string   `json:"image"`
	ContainerName string   `json:"containerName"`
	Ports         []string `json:"ports"` // 已发布端口 "8080:80"
}

// AppStatusChange 「一切安好」批量对账中发生状态变化的应用。
type AppStatusChange struct {
	ID         uint   `json:"id"`
	Name       string `json:"name"`
	From       string `json:"from"` // 正常 | 停用
	To         string `json:"to"`
	Containers int    `json:"containers"` // 该应用容器数（含已停止）
	Running    int    `json:"running"`    // 其中仍在运行（running/paused/restarting）的容器数
}

// AllGoodResult 「一切安好」执行结果：检查覆盖的应用/容器数与发生变化的引用。
type AllGoodResult struct {
	Apps              int               `json:"apps"` // 参与判定的应用数
	CheckedContainers int               `json:"checkedContainers"`
	NormalToDisabled  int               `json:"normalToDisabled"`
	DisabledToNormal  int               `json:"disabledToNormal"`
	Changes           []AppStatusChange `json:"changes"`
}

type ProjectInfo struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
	// Services 一级文件的服务（兼容旧前端与 MCP list）；Files 为全部文件明细。
	Services    []ServiceInfo     `json:"services"`
	Files       []ComposeFileInfo `json:"files"`
	PrimaryFile string            `json:"primaryFile"`
	Imported    bool              `json:"imported"`
	SiteID      *uint             `json:"siteId"`
	ID          uint              `json:"id"`
	HasDecl     bool              `json:"hasDecl"` // 存在 zjpanel.json（声明式导入）
	Decl        *DeclFile         `json:"decl,omitempty"`
	// 应用运维状态：停用只是面板状态标记（不碰容器与配置，不影响网站通知与安全判定）。
	Disabled   bool       `json:"disabled"`
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
}

type composeFile struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
}

type composeService struct {
	Image         string      `yaml:"image"`
	ContainerName string      `yaml:"container_name"`
	Ports         []yaml.Node `yaml:"ports"`
}

// 文件发现（一级/二级、变体提升、按文件解析）在 files.go。

// servicesOf 归一化端口条目（字符串 "8080:80" 或映射 {published,target}）。
// 按服务名排序：compose 文件里 services 是 map，Go 遍历顺序随机；不排序会导致
// 同一份文件每次扫描产出不同 JSON，既让 SyncDB 的「无变化不写库」失效，UI 服务顺序也会跳。
func servicesOf(f *composeFile) []ServiceInfo {
	var out []ServiceInfo
	for name, sv := range f.Services {
		info := ServiceInfo{Name: name, Image: sv.Image, ContainerName: sv.ContainerName}
		for _, pn := range sv.Ports {
			if pn.Kind == yaml.ScalarNode {
				info.Ports = append(info.Ports, pn.Value)
				continue
			}
			if pn.Kind == yaml.MappingNode {
				var pm struct {
					Published string `yaml:"published"`
					Target    string `yaml:"target"`
				}
				if err := pn.Decode(&pm); err == nil && pm.Published != "" {
					info.Ports = append(info.Ports, pm.Published+":"+pm.Target)
				}
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Scan 扫描根目录（一级），返回项目列表（附带已有导入记录）。
func (s *Service) Scan() ([]ProjectInfo, error) {
	var out []ProjectInfo
	entries, err := os.ReadDir(s.cfg.ComposeRoot)
	if err != nil {
		return out, nil
	}
	// 一次取出全部记录再按目录索引：目录多时不再每个项目查一次库。
	// 查询失败按「没有任何导入记录」处理（与原先逐目录 First 失败的语义一致）。
	recs := s.recordsByDir()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.cfg.ComposeRoot, e.Name())
		// 已从面板删除（hidden）的项目不再出现在列表，目录本身保持原样
		if rec, ok := recs[dir]; ok && rec.Hidden {
			continue
		}
		files, ferr := discoverComposeFiles(dir)
		if ferr != nil {
			continue
		}
		primary := files[0]
		pi := ProjectInfo{
			Name: firstNonEmpty(primaryName(dir, files), e.Name()), Dir: dir,
			Services: primary.Services, Files: files, PrimaryFile: primary.File,
		}
		if decl, derr := s.ReadDecl(dir); derr == nil && decl != nil {
			pi.HasDecl, pi.Decl = true, decl
		}
		if rec, ok := recs[dir]; ok {
			pi.ID, pi.Imported, pi.SiteID = rec.ID, rec.Imported, rec.SiteID
			pi.Disabled, pi.DisabledAt = rec.Disabled, rec.DisabledAt
		}
		out = append(out, pi)
	}
	return out, nil
}

// primaryName 一级 compose 文件里的 name 字段（缺省用目录名）。
func primaryName(dir string, files []ComposeFileInfo) string {
	if len(files) == 0 {
		return ""
	}
	if f, err := parseComposeFile(dir, files[0].File); err == nil {
		return f.Name
	}
	return ""
}

// recordsByDir 一次查询全部 compose 项目记录，按目录建索引（避免扫描时 N+1 查询）。
func (s *Service) recordsByDir() map[string]*model.ComposeProject {
	var recs []model.ComposeProject
	if err := s.db.Find(&recs).Error; err != nil {
		return map[string]*model.ComposeProject{}
	}
	m := make(map[string]*model.ComposeProject, len(recs))
	for i := range recs {
		m[recs[i].Dir] = &recs[i]
	}
	return m
}

// SyncDB 扫描并入库：新目录创建记录，已有记录仅在解析结果变化时刷新。
// 应用页每次激活都会调用扫描，无变化时空写会白白占用 SQLite 写锁并放大 WAL。
func (s *Service) SyncDB() ([]ProjectInfo, error) {
	list, err := s.Scan()
	if err != nil {
		return nil, err
	}
	recs := s.recordsByDir()
	for _, p := range list {
		services := mustJSON(p.Services)
		files := mustJSON(p.Files)
		if rec, ok := recs[p.Dir]; ok {
			if rec.Name == p.Name && rec.Services == services && rec.Files == files {
				continue
			}
			if err := s.db.Model(rec).Updates(map[string]any{"services": services, "files": files, "name": p.Name}).Error; err != nil {
				return nil, err
			}
			continue
		}
		rec := &model.ComposeProject{Name: p.Name, Dir: p.Dir, Services: services, Files: files}
		if err := s.db.Create(rec).Error; err != nil {
			return nil, err
		}
		recs[p.Dir] = rec
	}
	return list, nil
}

// ListProjects DB 项目记录（含存在性核对、关联网站与声明状态）。
// 关联网站按 sites.compose_project_id 归属统计，前端应用页与 AI 运维都以此判断应用是否「已有网站」。
func (s *Service) ListProjects() ([]map[string]any, error) {
	var recs []model.ComposeProject
	if err := s.db.Where("hidden = ?", false).Order("id").Find(&recs).Error; err != nil {
		return nil, err
	}
	sitesByProject, err := s.sitesByProject()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		_, statErr := os.Stat(r.Dir)
		sites := sitesByProject[r.ID]
		if sites == nil {
			sites = []map[string]any{}
		}
		hasDecl, declSiteCount := false, 0
		if decl, derr := s.ReadDecl(r.Dir); derr == nil && decl != nil {
			hasDecl, declSiteCount = true, len(decl.Sites)
		}
		out = append(out, map[string]any{
			"id": r.ID, "name": r.Name, "dir": r.Dir,
			"services": json.RawMessage(func() string {
				if r.Services == "" {
					return "[]"
				}
				return r.Services
			}()),
			"files": json.RawMessage(func() string {
				if r.Files == "" {
					return "[]"
				}
				return r.Files
			}()),
			"exists": statErr == nil, "imported": r.Imported,
			"siteId": r.SiteID, "disabled": r.Disabled, "disabledAt": r.DisabledAt,
			"sites": sites, "siteCount": len(sites),
			"hasDecl": hasDecl, "declSiteCount": declSiteCount,
			"createTime": r.CreatedAt,
		})
	}
	return out, nil
}

// sitesByProject 按 compose 项目分组关联网站（一次查询，避免每个项目单查）。
// 应用页与 AI 运维的「关联网站」口径统一取这里：只认 sites.compose_project_id，
// 不含「目录里有 nginx conf 但站点未在面板登记」的情况（那种要走 adopt 或新建站点）。
func (s *Service) sitesByProject() (map[uint][]map[string]any, error) {
	var sites []model.Site
	if err := s.db.Where("compose_project_id IS NOT NULL").Order("domain").Find(&sites).Error; err != nil {
		return nil, err
	}
	m := make(map[uint][]map[string]any, len(sites))
	for _, st := range sites {
		if st.ComposeProjectID == nil {
			continue
		}
		m[*st.ComposeProjectID] = append(m[*st.ComposeProjectID], map[string]any{
			"id": st.ID, "domain": st.Domain, "type": st.Type,
			"upstream": st.Upstream, "root": st.Root, "ssl": st.SSL,
			"maintenance": st.Maintenance, "composeFile": st.ComposeFile,
			"remark": st.Remark, "status": st.CheckStatus,
		})
	}
	return m, nil
}

// SetDisabled 设置应用运维状态：停用只是面板上的状态标记，不碰容器与配置，
// 也不影响网站状态通知（掉线/恢复仍按状态变化通知）与安全中心判定。
func (s *Service) SetDisabled(projectID uint, disabled bool) error {
	var rec model.ComposeProject
	if err := s.db.First(&rec, projectID).Error; err != nil {
		return fmt.Errorf("项目不存在")
	}
	upd := map[string]any{"disabled": disabled}
	if disabled {
		upd["disabled_at"] = time.Now()
	} else {
		upd["disabled_at"] = nil
	}
	return s.db.Model(&rec).Updates(upd).Error
}

// ReconcileAllGood 「一切安好？」批量对账：按容器实际状态修正各应用的运维状态。
// 规则：应用下有容器在运行（running/paused/restarting）就是「正常」；
// 全部容器都已停止（exited/dead/created），或压根没有容器，则为「停用」。
// 只更新状态确实变化的应用，并返回变化清单（含方向）。
// 停用仅是状态标记：不停止容器，也不影响网站状态通知。
func (s *Service) ReconcileAllGood() (AllGoodResult, error) {
	res := AllGoodResult{Changes: []AppStatusChange{}}
	if s.containerStatus == nil {
		return res, fmt.Errorf("容器状态来源不可用")
	}
	containers, err := s.containerStatus()
	if err != nil {
		return res, err
	}
	res.CheckedContainers = len(containers)

	var recs []model.ComposeProject
	if err := s.db.Where("hidden = ?", false).Order("id").Find(&recs).Error; err != nil {
		return res, err
	}
	now := time.Now()
	for _, rec := range recs {
		res.Apps++
		total, running := 0, 0
		for _, c := range containers {
			if !sameProjectLabel(c.Project, rec.Name) && !sameDirPath(c.Dir, rec.Dir) {
				continue
			}
			total++
			if containerUp(c.State) {
				running++
			}
		}
		wantDisabled := running == 0
		if rec.Disabled == wantDisabled {
			continue
		}
		upd := map[string]any{"disabled": wantDisabled}
		if wantDisabled {
			upd["disabled_at"] = now
		} else {
			upd["disabled_at"] = nil
		}
		if err := s.db.Model(&rec).Updates(upd).Error; err != nil {
			return res, err
		}
		change := AppStatusChange{ID: rec.ID, Name: rec.Name, Containers: total, Running: running}
		if wantDisabled {
			change.From, change.To = "正常", "停用"
			res.NormalToDisabled++
		} else {
			change.From, change.To = "停用", "正常"
			res.DisabledToNormal++
		}
		res.Changes = append(res.Changes, change)
	}
	return res, nil
}

// containerUp 容器是否算「还在运行」：暂停/重启中仍占用服务，不算彻底 down。
func containerUp(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running", "paused", "restarting":
		return true
	}
	return false
}

// HiddenProjects 已从面板删除的项目记录（「已删除」恢复入口用）。
// 目录仍存在才可恢复；目录已被用户删除的记录只保留在库里，不再展示。
func (s *Service) HiddenProjects() ([]map[string]any, error) {
	var recs []model.ComposeProject
	if err := s.db.Where("hidden = ?", true).Order("id").Find(&recs).Error; err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		_, statErr := os.Stat(r.Dir)
		out = append(out, map[string]any{
			"id": r.ID, "name": r.Name, "dir": r.Dir, "exists": statErr == nil,
		})
	}
	return out, nil
}

// Restore 恢复已删除的项目：仅解除 hidden 标记并回到列表，不重建站点（重新导入才建站）。
func (s *Service) Restore(projectID uint) error {
	var rec model.ComposeProject
	if err := s.db.First(&rec, projectID).Error; err != nil {
		return fmt.Errorf("项目不存在")
	}
	if _, err := os.Stat(rec.Dir); err != nil {
		return fmt.Errorf("项目目录已不存在，无法恢复: %s", rec.Dir)
	}
	if err := s.db.Model(&rec).Update("hidden", false).Error; err != nil {
		return err
	}
	// 恢复后顺手按当前 compose 文件刷新服务解析（删除期间文件可能已改）
	if files, ferr := discoverComposeFiles(rec.Dir); ferr == nil && len(files) > 0 {
		s.db.Model(&rec).Updates(map[string]any{
			"services": mustJSON(files[0].Services),
			"files":    mustJSON(files),
			"name":     firstNonEmpty(primaryName(rec.Dir, files), filepath.Base(rec.Dir)),
		})
	}
	return nil
}

// Import 导入 compose 项目的一个服务为反代站点（目录任意，只需已挂载进容器且含 compose 文件）。
// file 为空表示一级文件；二级变体只用于校验服务/端口与站点归属，不改变项目身份（目录）。
func (s *Service) Import(dir, file, serviceName, port, domain string, ssl bool) (*model.Site, error) {
	clean := filepath.Clean(dir)
	if !isAbsPath(clean) {
		return nil, fmt.Errorf("需要绝对路径（宿主机目录经挂载映射进容器，默认 /opt:/opt）")
	}
	if strings.Contains(clean, "..") {
		return nil, fmt.Errorf("非法路径")
	}
	if _, err := os.Stat(clean); err != nil {
		return nil, fmt.Errorf("目录不存在（确认已挂载进容器）: %s", clean)
	}
	primary, err := primaryComposeFile(clean)
	if err != nil {
		return nil, err
	}
	file, err = resolveComposeFile(clean, file)
	if err != nil {
		return nil, err
	}
	f, err := parseComposeFile(clean, file)
	if err != nil {
		return nil, err
	}
	if port == "" {
		return nil, fmt.Errorf("必须选择要反代的端口")
	}
	services := servicesOf(f)
	okName, okPort := false, false
	for _, sv := range services {
		if sv.Name == serviceName {
			okName = true
		}
		for _, p := range sv.Ports {
			if p == port || strings.HasPrefix(p, port+":") || strings.HasSuffix(p, ":"+port) {
				okPort = true
			}
		}
	}
	if !okName && !okPort {
		return nil, fmt.Errorf("服务 %q 或端口 %q 不在 %s 中", serviceName, port, file)
	}
	upstream := "127.0.0.1:" + port
	storedFile := composeFileValue(file, primary)
	remark := "compose: " + serviceName
	if storedFile != "" {
		remark = "compose: " + storedFile + " / " + serviceName
	}

	var rec model.ComposeProject
	if err := s.db.Where("dir = ?", clean).First(&rec).Error; err != nil {
		files, _ := discoverComposeFiles(clean)
		// Services 缓存始终表示一级文件的服务（所选文件可能是二级）
		primaryServices := services
		if len(files) > 0 {
			primaryServices = files[0].Services
		}
		name := firstNonEmpty(primaryName(clean, files), f.Name, filepath.Base(clean))
		rec = model.ComposeProject{Name: name, Dir: clean, Services: mustJSON(primaryServices), Files: mustJSON(files)}
		if err := s.db.Create(&rec).Error; err != nil {
			return nil, err
		}
	}
	// 先解除删除标记：下面可能按声明恢复站点，失败时也应让项目回到列表（避免站点已恢复但项目仍隐藏）
	s.db.Model(&rec).Update("hidden", false)
	// 删除后重新导入：目录里保留着 zjpanel.json，先按声明恢复原有站点，再叠加本次新增；
	// 否则末尾 WriteDecl 只写新站点，会把旧声明覆盖（下次导入就没得恢复）。
	if decl, derr := s.ReadDecl(clean); derr == nil && decl != nil && len(decl.Sites) > 0 {
		if _, _, _, serr := s.SyncDecl(rec.ID); serr != nil {
			return nil, serr
		}
	}
	siteRec, err := s.site.Create(site.SaveReq{
		Domain: domain, Type: "proxy", Upstream: upstream, SSL: ssl,
		ComposeProjectID: &rec.ID, ComposeFile: storedFile,
		Remark: remark,
	})
	if err != nil {
		return nil, err
	}
	s.db.Model(&rec).Updates(map[string]any{"imported": true, "site_id": siteRec.ID, "hidden": false})
	// 兼容导入：写出 zjpanel.json（下次导入/迁移直接读目录）
	_ = s.WriteDecl(rec.ID)
	return siteRec, nil
}

// composeFileValue 站点落库的 compose 文件：一级存空串（老数据同义），二级存文件名。
func composeFileValue(file, primary string) string {
	if file == primary {
		return ""
	}
	return file
}

// ImportDecl 按目录下的 zjpanel.json 恢复站点（删除/迁移后重新导入用）。
// 声明即事实来源：域名、类型、上游端口、SSL 均以声明为准，恢复后项目回到列表并标记已导入。
func (s *Service) ImportDecl(dir string) (int, int, error) {
	clean := filepath.Clean(dir)
	if !isAbsPath(clean) {
		return 0, 0, fmt.Errorf("需要绝对路径（宿主机目录经挂载映射进容器，默认 /opt:/opt）")
	}
	if strings.Contains(clean, "..") {
		return 0, 0, fmt.Errorf("非法路径")
	}
	if _, err := os.Stat(clean); err != nil {
		return 0, 0, fmt.Errorf("目录不存在（确认已挂载进容器）: %s", clean)
	}
	decl, err := s.ReadDecl(clean)
	if err != nil {
		return 0, 0, err
	}
	if decl == nil {
		return 0, 0, fmt.Errorf("目录下没有 %s，无法按声明导入", DeclFileName)
	}
	// 声明恢复同样需要目录里有可运行的 compose 文件（一级/二级都算）。
	files, err := discoverComposeFiles(clean)
	if err != nil {
		return 0, 0, err
	}
	var rec model.ComposeProject
	if err := s.db.Where("dir = ?", clean).First(&rec).Error; err != nil {
		rec = model.ComposeProject{Name: firstNonEmpty(decl.Project, primaryName(clean, files), filepath.Base(clean)), Dir: clean, Services: mustJSON(files[0].Services), Files: mustJSON(files)}
		if err := s.db.Create(&rec).Error; err != nil {
			return 0, 0, err
		}
	}
	// 解除删除标记：重新导入即回到列表
	if err := s.db.Model(&rec).Updates(map[string]any{"hidden": false}).Error; err != nil {
		return 0, 0, err
	}
	created, updated, _, err := s.SyncDecl(rec.ID)
	return created, updated, err
}

// actionArgs 构建 compose 生命周期命令参数（同步 Action 与异步 StartAction 共用）。
// file 为空取一级；二级变体只 -f 自身文件，不与一级叠加。
func (s *Service) actionArgs(rec *model.ComposeProject, file, action string) ([]string, error) {
	if _, err := os.Stat(rec.Dir); err != nil {
		return nil, fmt.Errorf("项目目录不存在: %s", rec.Dir)
	}
	name, err := resolveComposeFile(rec.Dir, file)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(rec.Dir, name)
	switch action {
	case "up":
		return []string{"compose", "-f", path, "up", "-d"}, nil
	case "down":
		return []string{"compose", "-f", path, "down"}, nil
	case "restart":
		return []string{"compose", "-f", path, "restart"}, nil
	case "logs":
		return []string{"compose", "-f", path, "logs", "--tail", "100"}, nil
	default:
		return nil, fmt.Errorf("未知操作: %s", action)
	}
}

// Action 项目生命周期：up/down/restart/logs（docker compose CLI，同步执行；
// MCP 等内部调用走此路径，面板 UI 走 StartAction 异步实时输出）
func (s *Service) Action(id uint, file, action string) (string, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, id).Error; err != nil {
		return "", fmt.Errorf("项目不存在")
	}
	args, err := s.actionArgs(&rec, file, action)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = rec.Dir
	out, err := cmd.CombinedOutput()
	// 被强制终止的进程其退出错误是裸的 "signal: killed"，必须换成能看懂的原因。
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("执行超时（超过 5 分钟已终止；面板 UI 的任务走空闲超时，不受此限）")
	}
	return string(out), err
}

// Refresh 重解析项目全部 compose 文件；若已导入站点的 upstream 端口在它所属文件里失效，
// 自动改为该文件的第一个发布端口。一级与二级各自按自己的端口表校验。
func (s *Service) Refresh(id uint) (string, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, id).Error; err != nil {
		return "", fmt.Errorf("项目不存在")
	}
	files, err := discoverComposeFiles(rec.Dir)
	if err != nil {
		return "", err
	}
	primary := files[0].File
	byFile := make(map[string][]ServiceInfo, len(files))
	for _, f := range files {
		byFile[f.File] = f.Services
	}
	s.db.Model(&rec).Updates(map[string]any{"services": mustJSON(files[0].Services), "files": mustJSON(files)})
	if !rec.Imported {
		return i18n.L("compose.refresh_services", nil), nil
	}
	var sites []model.Site
	if err := s.db.Where("compose_project_id = ?", rec.ID).Find(&sites).Error; err != nil {
		return "", err
	}
	if len(sites) == 0 {
		return i18n.L("compose.refresh_services_no_sites", nil), nil
	}
	var fixed []string
	for i := range sites {
		siteRec := &sites[i]
		file := siteRec.ComposeFile
		if file == "" {
			file = primary
		}
		services, ok := byFile[file]
		if !ok {
			// 所属文件已被删除：保留原 upstream，交由人工处理（声明同步会报出来）
			continue
		}
		newPort := portFix(siteRec.Upstream, services)
		if newPort == "" {
			continue
		}
		siteRec.Upstream = "127.0.0.1:" + newPort
		if err := s.db.Save(siteRec).Error; err != nil {
			return "", err
		}
		// 用 GenerateFor 而不是裸 GenerateProxyConf：必须保留安全策略 include，
		// 否则 compose 应用端口变化重建 conf 后，WAF/CC 封禁对该站点会静默失效。
		content := s.site.GenerateFor(*siteRec)
		if err := os.WriteFile(s.cfg.NginxPrefix+"/sites-available/"+siteRec.Domain+".conf", []byte(content), 0o644); err != nil {
			return "", err
		}
		fixed = append(fixed, fmt.Sprintf("%s → %s", siteRec.Domain, siteRec.Upstream))
	}
	if len(fixed) == 0 {
		return i18n.L("compose.refresh_services", nil), nil
	}
	if _, err := s.site.ReloadNginx(); err != nil {
		return "", fmt.Errorf("站点 conf 已更新，但 nginx 重载失败: %w", err)
	}
	return i18n.L("compose.refresh_changed", map[string]any{
		"n": len(fixed), "list": strings.Join(fixed, ", "),
	}), nil
}

// portFix 站点 upstream 端口是否仍在该文件里发布；失效则返回该文件第一个发布端口。
// 端口仍可用或该文件不再发布任何端口时返回空串（不改动）。
func portFix(upstream string, services []ServiceInfo) string {
	oldPort := strings.TrimPrefix(upstream, "127.0.0.1:")
	for _, sv := range services {
		for _, p := range sv.Ports {
			if p == oldPort || strings.HasPrefix(p, oldPort+":") || strings.HasSuffix(p, ":"+oldPort) {
				return ""
			}
		}
	}
	for _, sv := range services {
		for _, p := range sv.Ports {
			parts := strings.Split(p, ":")
			if len(parts) == 2 && parts[0] != "" {
				return parts[0]
			}
		}
	}
	return ""
}
