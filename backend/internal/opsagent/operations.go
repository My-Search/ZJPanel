package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

func (s *Service) LatestRun(sessionID uint) *model.OpsRun {
	var r model.OpsRun
	if s.db.Where("session_id = ?", sessionID).Order("id desc").Limit(1).Find(&r).Error != nil || r.ID == 0 {
		return nil
	}
	return &r
}

// Records 按主键游标分页，删除聊天记录后仍可从全部记录追溯。
func (s *Service) Records(kind string, session, incident, before uint) (any, error) {
	q := s.db.Order("id desc").Limit(30)
	if before > 0 {
		q = q.Where("id < ?", before)
	}
	if session > 0 {
		if kind == "incidents" {
			q = q.Where("id IN (?)", s.db.Model(&model.OpsSignal{}).Select("incident_id").Where("session_id = ?", session))
		} else {
			q = q.Where("session_id = ?", session)
		}
	}
	var items any
	switch kind {
	case "runs":
		items = &[]model.OpsRun{}
	case "changes":
		items = &[]model.OpsChange{}
		q = q.Omit("snapshot", "revision")
	case "incidents":
		items = &[]model.OpsIncident{}
	case "signals":
		if incident == 0 {
			return nil, gorm.ErrInvalidData
		}
		q = q.Where("incident_id = ?", incident)
		items = &[]model.OpsSignal{}
	default:
		return nil, gorm.ErrInvalidData
	}
	if err := q.Find(items).Error; err != nil {
		return nil, err
	}
	if rows, ok := items.(*[]model.OpsChange); ok && s.box != nil {
		for i := range *rows {
			c := &(*rows)[i]
			if c.DiffEnc != "" {
				c.Diff, _ = s.box.OpenCtx(diffContext(c.ID), c.DiffEnc)
				c.DiffEnc = ""
			}
		}
	}
	return items, nil
}

func operationsTool() agentTool {
	return agentTool{Name: "ops_context", Builtin: true, Desc: "查询运维事实：故障信号、处置证据、同资源已核验复盘、站点关联应用/容器/服务/端口/挂载/证书、主机转发依赖和本会话验收。可用 siteId/domain、projectId、certTaskId、hostId 或 incidentId 缩小范围。近24小时关联仅供比对，不能推断因果。", Schema: map[string]any{"type": "object", "properties": map[string]any{
		"siteId": map[string]any{"type": "integer"}, "domain": map[string]any{"type": "string"}, "hostId": map[string]any{"type": "integer"}, "projectId": map[string]any{"type": "integer"}, "certTaskId": map[string]any{"type": "integer"}, "incidentId": map[string]any{"type": "integer"},
	}}}
}

// 只投影排障需要的字段，绝不把整行主机、Compose 环境变量、证书私钥交给模型。
func (s *Service) operationsContext(ctx context.Context, sess *model.OpsAgentSession, args map[string]any) toolOutcome {
	data, err := s.operationFacts(ctx, sess, args)
	if err != nil {
		return toolOutcome{Failed: true, Text: i18n.L("opsagent.ops.load", nil)}
	}
	return toolOutcome{Text: string(mustJSON(data))}
}
func (s *Service) operationFacts(ctx context.Context, sess *model.OpsAgentSession, args map[string]any) (map[string]any, error) {
	out := map[string]any{"verification": s.verificationContext(sess.ID)}
	host, siteID, project := resourceID(args["hostId"]), resourceID(args["siteId"]), resourceID(args["projectId"])
	incidentID := resourceID(args["incidentId"])
	certID := resourceID(args["certTaskId"])
	var related []string
	domain := strings.TrimSpace(strArg(args, "domain"))
	if host == 0 && sess.HostID != nil {
		host = *sess.HostID
	}
	if incidentID == 0 && strings.HasPrefix(sess.Source, "event:") {
		var signal model.OpsSignal
		if err := s.db.Where("session_id = ?", sess.ID).Order("id desc").Limit(1).Find(&signal).Error; err != nil {
			return nil, err
		}
		incidentID = signal.IncidentID
	}
	resource := ""
	if incidentID != 0 {
		var incident model.OpsIncident
		if err := s.db.First(&incident, incidentID).Error; err != nil {
			return nil, err
		}
		if incident.Status != "resolved" || incident.ReviewUntil == nil || !time.Now().Before(*incident.ReviewUntil) {
			incident.Review = ""
		}
		var signals []model.OpsSignal
		if err := s.db.Where("incident_id = ?", incidentID).Order("id desc").Limit(12).Find(&signals).Error; err != nil {
			return nil, err
		}
		report, err := s.IncidentReport(incidentID)
		if err != nil {
			return nil, err
		}
		out["incident"], out["signals"], out["response"] = incident, signals, report
		resource = incident.Resource
		if host == 0 {
			host = incident.HostID
		}
		if strings.HasPrefix(resource, "cert:") && certID == 0 {
			certID = resourceID(strings.TrimPrefix(resource, "cert:"))
		}
		if strings.HasPrefix(resource, "site:") && domain == "" && project == 0 && siteID == 0 {
			domain, _, _ = strings.Cut(strings.TrimPrefix(resource, "site:"), "/ip:")
		}
	}
	if host != 0 {
		var links []model.PortForward
		if err := s.db.Where("host_id = ? OR dst_host_id = ?", host, host).Select("id,name,enabled,host_id,dst_host_id,listen_port,target_port,dst_addr,target_addr,protocol").Order("id").Limit(20).Find(&links).Error; err != nil {
			return nil, err
		}
		out["forwarding"] = links
	}
	if siteID != 0 || domain != "" || project != 0 || certID != 0 {
		q := s.db.Model(&model.Site{})
		switch {
		case siteID > 0:
			q = q.Where("id = ?", siteID)
		case domain != "":
			q = q.Where("domain = ?", domain)
		case project > 0:
			q = q.Where("compose_project_id = ?", project)
		default:
			q = q.Where("cert_task_id = ?", certID)
		}
		var sites []struct {
			ID               uint       `json:"id"`
			Domain           string     `json:"domain"`
			Upstream         string     `json:"upstream"`
			SSL              bool       `json:"ssl"`
			CertTaskID       *uint      `json:"certTaskId"`
			ComposeProjectID *uint      `json:"composeProjectId"`
			ComposeFile      string     `json:"composeFile"`
			Maintenance      bool       `json:"maintenance"`
			Advanced         bool       `json:"advanced"`
			CheckStatus      string     `json:"checkStatus"`
			CheckCode        int        `json:"checkCode"`
			CheckCertDays    int        `json:"checkCertDays"`
			CheckedAt        *time.Time `json:"checkedAt"`
		}
		if err := q.Select("id,domain,upstream,ssl,cert_task_id,compose_project_id,compose_file,maintenance,advanced,check_status,check_code,check_cert_days,checked_at").Order("id").Limit(20).Scan(&sites).Error; err != nil {
			return nil, err
		}
		for i, st := range sites {
			related = append(related, "site:"+st.Domain)
			if st.CertTaskID != nil {
				related = append(related, fmt.Sprintf("cert:%d", *st.CertTaskID))
			}
			sites[i].Upstream = displayLines(st.Upstream)
		}
		if len(sites) == 1 {
			if resource == "" {
				resource = "site:" + sites[0].Domain
			}
			if certID == 0 && sites[0].CertTaskID != nil {
				certID = *sites[0].CertTaskID
			}
			if project == 0 && sites[0].ComposeProjectID != nil {
				project = *sites[0].ComposeProjectID
			}
		}
		out["sites"] = sites
	}
	if certID != 0 {
		var cert model.CertTask
		if err := s.db.Select("id,name,domains,enabled,last_run_id").Where("id = ?", certID).Limit(1).Find(&cert).Error; err != nil {
			return nil, err
		}
		if cert.ID != 0 {
			out["certificate"] = map[string]any{"id": cert.ID, "name": cert.Name, "domains": cert.DomainList(), "enabled": cert.Enabled, "lastRunId": cert.LastRunID}
		}
	}
	if project > 0 {
		var app model.ComposeProject
		if err := s.db.Select("id,name,dir,services,disabled").First(&app, project).Error; err != nil {
			return nil, err
		}
		var services []struct {
			Name  string   `json:"name"`
			Image string   `json:"image"`
			Ports []string `json:"ports"`
		}
		if json.Unmarshal([]byte(app.Services), &services) != nil {
			services = nil
		}
		var domains []string
		if err := s.db.Model(&model.Site{}).Where("compose_project_id = ?", project).Order("id").Limit(30).Pluck("domain", &domains).Error; err != nil {
			return nil, err
		}
		for _, d := range domains {
			related = append(related, "site:"+d)
		}
		if s.apps.runtime != nil {
			runtimeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			workloads, err := s.apps.runtime.ComposeRuntime(runtimeCtx, app.Dir)
			cancel()
			if err != nil {
				out["runtimeUnavailable"] = true
			} else {
				out["containers"] = workloads
			}
		}
		out["application"] = map[string]any{"projectId": app.ID, "name": app.Name, "disabled": app.Disabled, "services": services[:min(20, len(services))], "domains": domains}
	}
	links, err := s.relatedIncidents(incidentID, host, related)
	if err != nil {
		return nil, err
	}
	if len(links) > 0 {
		out["relatedLast24h"] = links
	}
	if resource != "" || host != 0 {
		var lessons []model.OpsIncident
		q := s.db.Where("status = ? AND review_until > ? AND review <> ''", "resolved", time.Now())
		if resource != "" {
			q = q.Where("resource = ?", resource)
		} else {
			q = q.Where("host_id = ?", host)
		}
		if err := q.Order("updated_at desc").Limit(3).Find(&lessons).Error; err != nil {
			return nil, err
		}
		out["operatorReviews"] = lessons
	}
	if len(mustJSON(out)) > 48000 {
		return nil, fmt.Errorf("operations context exceeds limit")
	}
	return out, nil
}
