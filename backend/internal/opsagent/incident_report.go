package opsagent

import (
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/model"
)

// IncidentReport 是按台账生成的事实复盘，和人工确认的根因分开；不依赖聊天记录。
type IncidentReport struct {
	Sessions int64            `json:"sessions"`
	Changes  int64            `json:"changes"`
	Recent   []incidentAction `json:"recent"`
}

type incidentAction struct {
	ID        uint      `json:"id"`
	SessionID uint      `json:"sessionId"`
	Tool      string    `json:"tool"`
	Action    string    `json:"action"`
	Operation string    `json:"operation"`
	Target    string    `json:"target"`
	Status    string    `json:"status"`
	Evidence  string    `json:"evidence"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *Service) IncidentReport(id uint) (IncidentReport, error) {
	var report IncidentReport
	if id == 0 {
		return report, gorm.ErrInvalidData
	}
	q := s.db.Model(&model.OpsSignal{}).Where("incident_id = ? AND session_id > 0", id).Distinct("session_id")
	if err := q.Count(&report.Sessions).Error; err != nil {
		return report, err
	}
	changes := s.db.Model(&model.OpsChange{}).Where("session_id IN (?)", q)
	if err := changes.Count(&report.Changes).Error; err != nil {
		return report, err
	}
	if err := changes.Select("id, session_id, tool, action, operation, target, status, evidence, created_at").Order("id desc").Limit(12).Scan(&report.Recent).Error; err != nil {
		return report, err
	}
	for i := range report.Recent {
		report.Recent[i].Evidence = trunc(report.Recent[i].Evidence, 320)
	}
	return report, nil
}

// 关联只使用明确的资源归属及时间窗口，不把同时发生当成相同根因，也不合并处置权限。
func (s *Service) relatedIncidents(id, host uint, resources []string) ([]model.OpsIncident, error) {
	var list []model.OpsIncident
	if host == 0 && len(resources) == 0 {
		return list, nil
	}
	q := s.db.Select("id,resource,host_id,latest,severity,count,status,created_at,updated_at").Where("id <> ? AND updated_at >= ?", id, time.Now().Add(-24*time.Hour))
	if host != 0 {
		q = q.Where("(host_id = ? OR resource IN ?)", host, resources)
	} else {
		q = q.Where("resource IN ?", resources)
	}
	err := q.Order("updated_at desc").Limit(10).Find(&list).Error
	return list, err
}
