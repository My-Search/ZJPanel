package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"zjpanel/backend/internal/compose"
	"zjpanel/backend/internal/docker"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/sitecheck"
)

type workloadReader interface {
	ComposeRuntime(context.Context, string) ([]docker.Workload, error)
}

type applicationServices struct {
	job     func(uint, string) *compose.JobView
	runtime workloadReader
}

func (s *Service) SetApplicationServices(projects *compose.Service, runtime workloadReader) {
	s.apps = applicationServices{runtime: runtime, job: func(id uint, file string) *compose.JobView {
		job := projects.LatestJob(id, file)
		if job == nil {
			return nil
		}
		// 不读取或持久化构建日志。
		return job.View(1 << 30)
	}}
}

type deploymentCheck struct {
	project     model.ComposeProject
	file, jobID string
	sites       []model.Site
	pending     bool
}

func (s *Service) planApplication(p *ChangePlan, args map[string]any) {
	p.Operation = trunc(strings.TrimSpace(strArg(args, "op")), 48)
	if p.Action == "import" || p.Action == "add_site" {
		p.Check = "site"
	}
	if p.Action == "container_action" {
		return
	}
	if p.Action == "action" && p.Operation == "" {
		p.Operation = "up"
	}
	var project model.ComposeProject
	q := s.db.Select("id,name,dir,services,files")
	if id := resourceID(args["projectId"]); id != 0 {
		q = q.Where("id = ?", id)
	} else if dir := strings.TrimSpace(strArg(args, "dir")); dir != "" {
		q = q.Where("dir = ?", path.Clean(dir))
	} else {
		return
	}
	if q.First(&project).Error != nil {
		return
	}
	if p.Action != "add_site" && p.Action != "import" {
		p.Target = fmt.Sprintf("%s (#%d)", project.Name, project.ID)
	}
	var sites []model.Site
	if s.db.Where("compose_project_id = ?", project.ID).Select("id,domain,compose_file").Order("id").Limit(31).Find(&sites).Error != nil {
		return
	}
	for _, st := range sites {
		p.SiteNames = append(p.SiteNames, st.Domain)
	}
	if p.Action != "action" || (p.Operation != "up" && p.Operation != "restart") {
		return
	}
	p.Check = "deployment"
	p.app = &deploymentCheck{project: project, file: strings.TrimSpace(strArg(args, "file")), sites: sites}
}

func (s *Service) sameProject(a *deploymentCheck) bool {
	var count int64
	return s.db.Model(&model.ComposeProject{}).Where("id = ? AND dir = ? AND services = ? AND files = ?", a.project.ID, a.project.Dir, a.project.Services, a.project.Files).Count(&count).Error == nil && count == 1
}

// 只核验本次 action 返回的精确任务；LatestJob 可能已被用户发起的新任务替换。
func (s *Service) checkDeployment(ctx context.Context, p *ChangePlan) string {
	a := p.app
	a.pending = false
	if a.jobID == "" || s.apps.job == nil {
		return "unverified"
	}
	job := s.apps.job(a.project.ID, a.file)
	if job == nil || job.ID != a.jobID || job.ProjectID != a.project.ID || job.Action != p.Operation {
		return "unknown"
	}
	p.Evidence = fmt.Sprintf("job:%s · %s", job.ID, job.Status)
	switch job.Status {
	case "running":
		a.pending = true
		return "unverified"
	case "error":
		return "failed"
	case "success":
	default:
		return "unknown"
	}
	if !s.sameProject(a) {
		return "conflict"
	}
	if s.apps.runtime == nil {
		return "unverified"
	}
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	containers, err := s.apps.runtime.ComposeRuntime(checkCtx, a.project.Dir)
	if err != nil {
		return "unverified"
	}
	var files []compose.ComposeFileInfo
	if json.Unmarshal([]byte(a.project.Files), &files) != nil {
		return "unverified"
	}
	var selected compose.ComposeFileInfo
	for _, file := range files {
		if job.File == "" && file.Primary || job.File != "" && job.File == file.File {
			selected = file
			break
		}
	}
	if selected.File == "" || len(selected.Services) == 0 {
		return "unverified"
	}
	partial, failed := len(a.sites) > 30, false
	for _, svc := range selected.Services {
		found := false
		for _, c := range containers {
			if c.File != selected.File || c.Service != svc.Name {
				continue
			}
			found = true
			p.Evidence += fmt.Sprintf("\n%s · %s %s · restarts=%d", truncLine(c.Name, 80), c.State, c.Health, c.Restarts)
			if c.State != "running" || c.Health == "unhealthy" {
				failed = true
			}
			if c.Health != "healthy" {
				partial = true
			}
			for _, port := range svc.Ports {
				if !slices.Contains(c.Ports, port) {
					partial = true
					p.Evidence += " · ?" + truncLine(port, 32)
				} else {
					p.Evidence += " · " + port
				}
			}
		}
		if !found {
			partial = true
			p.Evidence += "\n" + truncLine(svc.Name, 80) + " · ?"
		}
	}
	checked := 0
	for _, st := range a.sites {
		if st.ComposeFile != job.File && st.ComposeFile != selected.File {
			continue
		}
		if checked >= 8 || checkCtx.Err() != nil {
			partial = true
			break
		}
		t := s.probeTarget(st.ID)
		if t == nil {
			partial = true
			continue
		}
		if t.site.Domain != st.Domain || t.site.ComposeProjectID == nil || *t.site.ComposeProjectID != a.project.ID || t.site.ComposeFile != st.ComposeFile {
			return "conflict"
		}
		r := s.probe(checkCtx, t)
		checked++
		p.Evidence += fmt.Sprintf("\n%s · %s · %s", st.Domain, t.scope(), probeEvidence(r))
		if definiteFailure(r) {
			failed = true
		}
		if r.Status != sitecheck.StatusOnline {
			partial = true
		}
	}
	current := s.apps.job(a.project.ID, a.file)
	if current == nil || current.ID != job.ID || !s.sameProject(a) {
		return "conflict"
	}
	if failed {
		return "failed"
	}
	if partial || checked == 0 || checkCtx.Err() != nil {
		return "unverified"
	}
	return "verified"
}

var errDeploymentHalted = errors.New("deployment verification failed")

// 不改变异步工具的返回语义。模型查询任务或准备收尾时复核；未终结的任务仍保留待核验，绝不重发。
func (s *Service) settleDeployments(ctx context.Context, run *sessionRun, final bool) (changed bool, err error) {
	deadline := time.Now().Add(30 * time.Second)
	for len(run.deployments) > 0 && ctx.Err() == nil {
		pending := run.deployments[:0]
		for _, p := range run.deployments {
			status := s.checkDeployment(ctx, p)
			if p.app.pending {
				pending = append(pending, p)
				continue
			}
			if err := s.transition(p, status); err != nil {
				return false, err
			}
			if p.haltsRun() {
				err = errDeploymentHalted
			}
			changed = true
		}
		run.deployments = pending
		if !final || changed || len(pending) == 0 || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return changed, nil
		case <-time.After(time.Second):
		}
	}
	return changed, err
}
