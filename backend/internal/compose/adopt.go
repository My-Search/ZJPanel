package compose

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"zjpanel/backend/internal/model"
)

// 「关联已有网站」：把面板里已经存在、但还没有 compose 归属的网站挂到当前应用。
// 与 Import 不同，这里不新建站点、不改反代目标与 SSL，只补 compose 归属并写回 zjpanel.json。
//
// 疑似判定（按可靠度从高到低，命中任一即为疑似）：
//  1. 运行中容器：站点反代端口 = 本项目容器发布到宿主机的端口（容器归属按 compose 标签的
//     project / working_dir 判断，与前端「项目容器」列表同一口径）；
//  2. compose 文件：站点反代端口 = 项目任一 compose 文件的发布端口；
//  3. 静态站点：静态目录位于项目目录内。
//
// 用户反馈的典型场景：先手工建了站点指向 127.0.0.1:8080，之后才导入 compose 应用，
// 网站列表里看不到它，只能删掉重建。这里把它列出来一键关联即可。

// ContainerPort 运行中容器的一条发布端口（由 boot 从 docker 服务适配注入，compose 包不直接依赖 docker）。
type ContainerPort struct {
	Project string // com.docker.compose.project 标签
	Dir     string // com.docker.compose.project.working_dir 标签
	Name    string // 容器名
	Public  int    // 宿主端口
	Private int    // 容器端口
}

// AdoptCandidate 可关联到当前应用的网站（附疑似标记与判定理由）。
type AdoptCandidate struct {
	SiteID    uint     `json:"siteId"`
	Domain    string   `json:"domain"`
	Type      string   `json:"type"`
	Upstream  string   `json:"upstream"`
	Root      string   `json:"root"`
	SSL       bool     `json:"ssl"`
	Remark    string   `json:"remark"`
	Port      string   `json:"port"`      // 站点反代端口（upstream 里的端口）
	Suspected bool     `json:"suspected"` // 疑似属于本应用：列表排序置顶
	Running   bool     `json:"running"`   // 命中的端口来自运行中的本项目容器
	Service   string   `json:"service"`   // 命中的 compose 服务名（能对上时）
	Reasons   []string `json:"reasons"`   // 疑似判定理由（前端 tooltip）
}

// SetContainerPortProvider 注入运行中容器的发布端口来源（boot 装配 docker 服务后调用）。
func (s *Service) SetContainerPortProvider(f func() ([]ContainerPort, error)) {
	s.containerPorts = f
}

// PortSuggestion 本项目发布到宿主机的端口（compose 声明或运行中容器实际发布）。
// 「添加网站」时用来提示「哪些端口还没有网站」，点一下即可带着服务/端口去新建。
type PortSuggestion struct {
	Service       string `json:"service"`       // compose 服务名（容器线索可能为空）
	File          string `json:"file"`          // 所属 compose 文件（一级为空串）
	HostPort      string `json:"hostPort"`      // 宿主端口（反代目标端口）
	ContainerPort string `json:"containerPort"` // 容器内端口（仅运行中容器线索有）
	Container     string `json:"container"`     // 容器名（仅运行中容器线索有）
	Running       bool   `json:"running"`
	SiteCount     int    `json:"siteCount"` // 已有多少网站指向该端口
}

// PortSuggestions 汇总项目可反代的宿主端口，标注是否已有网站、是否正在运行。
// 排序：无网站的在前（提示新建），同组按端口升序。
func (s *Service) PortSuggestions(projectID uint) ([]PortSuggestion, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, projectID).Error; err != nil {
		return nil, fmt.Errorf("项目不存在")
	}
	// 端口 → 已有站点数（全站口径：不同域名指向同一 upstream 端口是合法的）
	siteCount := map[string]int{}
	var sites []model.Site
	if err := s.db.Select("upstream").Find(&sites).Error; err == nil {
		for _, st := range sites {
			if p := sitePort(st.Upstream); p != "" {
				siteCount[p]++
			}
		}
	}
	byPort := map[string]*PortSuggestion{}
	order := []string{}
	add := func(sug PortSuggestion) {
		if cur, ok := byPort[sug.HostPort]; ok {
			// 已有同端口：补全线索（compose 声明与容器实际发布互相印证）
			if sug.Service != "" && cur.Service == "" {
				cur.Service, cur.File = sug.Service, sug.File
			}
			if sug.Running {
				cur.Running, cur.Container, cur.ContainerPort = true, sug.Container, sug.ContainerPort
			}
			return
		}
		byPort[sug.HostPort] = &sug
		order = append(order, sug.HostPort)
	}
	// compose 文件声明
	if files, err := discoverComposeFiles(rec.Dir); err == nil {
		for _, f := range files {
			for _, sv := range f.Services {
				for _, p := range sv.Ports {
					hp := hostPortOf(p)
					if hp == "" {
						continue
					}
					file := f.File
					if f.Primary {
						file = ""
					}
					add(PortSuggestion{Service: sv.Name, File: file, HostPort: hp})
				}
			}
		}
	}
	// 运行中容器实际发布（容器里可能还有 compose 未声明的端口，比如被 override 覆盖）
	if s.containerPorts != nil {
		if list, err := s.containerPorts(); err == nil {
			for _, c := range list {
				if c.Public <= 0 || (!sameProjectLabel(c.Project, rec.Name) && !sameDirPath(c.Dir, rec.Dir)) {
					continue
				}
				add(PortSuggestion{
					HostPort: strconv.Itoa(c.Public), ContainerPort: strconv.Itoa(c.Private),
					Container: strings.TrimPrefix(c.Name, "/"), Running: true,
				})
			}
		}
	}
	out := make([]PortSuggestion, 0, len(order))
	for _, p := range order {
		sug := *byPort[p]
		sug.SiteCount = siteCount[p]
		out = append(out, sug)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].SiteCount == 0) != (out[j].SiteCount == 0) {
			return out[i].SiteCount == 0
		}
		return atoiSafe(out[i].HostPort) < atoiSafe(out[j].HostPort)
	})
	return out, nil
}

func atoiSafe(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1 << 30
	}
	return n
}

// AdoptCandidates 列出面板中尚无 compose 归属的网站，疑似属于本应用的置顶。
func (s *Service) AdoptCandidates(projectID uint) ([]AdoptCandidate, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, projectID).Error; err != nil {
		return nil, fmt.Errorf("项目不存在")
	}
	// compose 文件的发布端口 → 服务名（端口可被多个服务共用，保留首个）
	filePorts := map[string]string{}
	if files, err := discoverComposeFiles(rec.Dir); err == nil {
		for _, f := range files {
			for _, sv := range f.Services {
				for _, p := range sv.Ports {
					hp := hostPortOf(p)
					if hp == "" {
						continue
					}
					if _, ok := filePorts[hp]; !ok {
						filePorts[hp] = sv.Name
					}
				}
			}
		}
	}
	// 运行中容器发布端口 → 容器名（只统计属于本应用的容器）
	runningPorts := map[string]string{}
	if s.containerPorts != nil {
		if list, err := s.containerPorts(); err == nil {
			for _, c := range list {
				if c.Public <= 0 {
					continue
				}
				if !sameProjectLabel(c.Project, rec.Name) && !sameDirPath(c.Dir, rec.Dir) {
					continue
				}
				runningPorts[strconv.Itoa(c.Public)] = c.Name
			}
		}
	}

	var sites []model.Site
	if err := s.db.Where("compose_project_id IS NULL").Order("domain").Find(&sites).Error; err != nil {
		return nil, err
	}
	out := make([]AdoptCandidate, 0, len(sites))
	for _, st := range sites {
		cand := AdoptCandidate{
			SiteID: st.ID, Domain: st.Domain, Type: st.Type,
			Upstream: st.Upstream, Root: st.Root, SSL: st.SSL, Remark: st.Remark,
		}
		cand.Port = sitePort(st.Upstream)
		if cand.Port != "" {
			if svc, ok := filePorts[cand.Port]; ok {
				cand.Suspected = true
				cand.Service = svc
				cand.Reasons = append(cand.Reasons,
					fmt.Sprintf("反代端口 %s 与 compose 服务 %s 的发布端口一致", cand.Port, svc))
			}
			if name, ok := runningPorts[cand.Port]; ok {
				cand.Suspected = true
				cand.Running = true
				cand.Reasons = append(cand.Reasons,
					fmt.Sprintf("端口 %s 正由本项目容器 %s 发布", cand.Port, strings.TrimPrefix(name, "/")))
			}
		}
		if st.Type == "static" && st.Root != "" && pathWithin(st.Root, rec.Dir) {
			cand.Suspected = true
			cand.Reasons = append(cand.Reasons, "静态目录位于本应用目录内")
		}
		out = append(out, cand)
	}
	// 疑似在前，组内按域名排序（前端表格直接按返回顺序展示）
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Suspected != out[j].Suspected {
			return out[i].Suspected
		}
		return out[i].Domain < out[j].Domain
	})
	return out, nil
}

// Adopt 把已有网站关联到应用（不改反代目标/SSL/维护状态，只补归属）。
// file 为空表示项目一级文件；二级变体只影响站点归属，不改变项目身份。
// 返回实际关联数与被跳过（已归属其它应用）的域名。
func (s *Service) Adopt(projectID uint, siteIDs []uint, file string) (int, []string, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, projectID).Error; err != nil {
		return 0, nil, fmt.Errorf("项目不存在")
	}
	if len(siteIDs) == 0 {
		return 0, nil, fmt.Errorf("请选择要关联的网站")
	}
	primary, err := primaryComposeFile(rec.Dir)
	if err != nil {
		return 0, nil, err
	}
	name, err := resolveComposeFile(rec.Dir, file)
	if err != nil {
		return 0, nil, err
	}
	storedFile := composeFileValue(name, primary)

	adopted := 0
	skipped := []string{}
	for _, id := range siteIDs {
		var st model.Site
		if err := s.db.First(&st, id).Error; err != nil {
			continue // 已被删除的站点直接忽略
		}
		if st.ComposeProjectID != nil && *st.ComposeProjectID != rec.ID {
			skipped = append(skipped, st.Domain)
			continue
		}
		if err := s.db.Model(&st).Updates(map[string]any{
			"compose_project_id": rec.ID, "compose_file": storedFile,
		}).Error; err != nil {
			return adopted, skipped, err
		}
		adopted++
	}
	if adopted == 0 {
		if len(skipped) > 0 {
			return 0, skipped, fmt.Errorf("所选网站已归属其它应用: %s", strings.Join(skipped, "、"))
		}
		return 0, skipped, fmt.Errorf("没有可关联的网站")
	}
	// 关联网站数量变化 → imported/site_id 跟随；归属写回目录下的 zjpanel.json
	var linked []model.Site
	s.db.Where("compose_project_id = ?", rec.ID).Find(&linked)
	s.applyImportedState(&rec, linked)
	if err := s.WriteDecl(rec.ID); err != nil {
		return adopted, skipped, err
	}
	return adopted, skipped, nil
}

// Unlink 取消网站与应用的关联：站点本身保留（nginx 配置、运行状态、SSL 均不动），
// 只清空 compose 归属并回写 zjpanel.json（声明同步移除，之后「按声明同步」不会把它带回来）。
// file 归属随空串清掉；站点回到「全部网站」的未归属状态，可再次被关联/导入。
func (s *Service) Unlink(projectID uint, siteIDs []uint) (int, []string, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, projectID).Error; err != nil {
		return 0, nil, fmt.Errorf("项目不存在")
	}
	if len(siteIDs) == 0 {
		return 0, nil, fmt.Errorf("请选择要取消关联的网站")
	}
	unlinked := 0
	skipped := []string{}
	for _, id := range siteIDs {
		var st model.Site
		if err := s.db.First(&st, id).Error; err != nil {
			continue // 已被删除的站点直接忽略
		}
		if st.ComposeProjectID == nil || *st.ComposeProjectID != rec.ID {
			skipped = append(skipped, st.Domain)
			continue
		}
		if err := s.db.Model(&st).Updates(map[string]any{
			"compose_project_id": nil, "compose_file": "",
		}).Error; err != nil {
			return unlinked, skipped, err
		}
		unlinked++
	}
	if unlinked == 0 {
		if len(skipped) > 0 {
			return 0, skipped, fmt.Errorf("所选网站不属于该应用: %s", strings.Join(skipped, "、"))
		}
		return 0, skipped, fmt.Errorf("没有可取消关联的网站")
	}
	// 关联网站数量变化 → imported/site_id 跟随；声明文件只保留剩余站点。
	var linked []model.Site
	s.db.Where("compose_project_id = ?", rec.ID).Find(&linked)
	s.applyImportedState(&rec, linked)
	if err := s.WriteDecl(rec.ID); err != nil {
		return unlinked, skipped, err
	}
	return unlinked, skipped, nil
}

// hostPortOf 从 compose 端口条目取宿主端口："8080:80"、"127.0.0.1:8080:80"、"[::1]:8080:80" → 8080。
// 单值条目（"8080"）是容器端口、宿主随机；端口段与 UDP/SCTP 不能作为 HTTP 反代目标，一律返回空。
func hostPortOf(entry string) string {
	e := strings.TrimSpace(entry)
	if e == "" || strings.ContainsAny(e, "/-") {
		return ""
	}
	parts := strings.Split(e, ":")
	if len(parts) < 2 {
		return ""
	}
	host := parts[len(parts)-2]
	if _, err := strconv.Atoi(host); err != nil {
		return ""
	}
	return host
}

// sitePort 站点反代目标里的端口（去掉路径前缀后取最后一段数字端口）。
func sitePort(upstream string) string {
	u := strings.TrimSpace(upstream)
	if i := strings.IndexByte(u, '/'); i >= 0 {
		u = u[:i]
	}
	if i := strings.LastIndexByte(u, ':'); i >= 0 && i+1 < len(u) {
		p := u[i+1:]
		if _, err := strconv.Atoi(p); err == nil {
			return p
		}
	}
	return ""
}

// sameProjectLabel compose 项目标签与面板项目名比对：标签是 sanitize 后的小写名，
// 面板名可能含大写/空格，这里按「忽略大小写 + 去掉非字母数字下划线连字符」比较。
func sameProjectLabel(label, name string) bool {
	return sanitizeProjectName(label) != "" && sanitizeProjectName(label) == sanitizeProjectName(name)
}

func sanitizeProjectName(v string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(v)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sameDirPath 两个目录是否同一路径（忽略大小写、分隔符与末尾斜杠）。
func sameDirPath(a, b string) bool {
	na, nb := normPath(a), normPath(b)
	return na != "" && na == nb
}

func normPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	return strings.ToLower(strings.TrimRight(p, "/"))
}

// pathWithin child 是否等于 parent 或位于其子目录内。
func pathWithin(child, parent string) bool {
	c, p := normPath(child), normPath(parent)
	if c == "" || p == "" {
		return false
	}
	return c == p || strings.HasPrefix(c, p+"/")
}
