package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/model"
)

var AuditCommands = map[string]string{
	"ssh": "ssh_audit", "accounts": "accounts_audit", "persistence": "persistence_audit", "exposure": "exposure_audit", "webshell": "webshell_audit",
	"system": "system_audit", "docker": "docker_audit", "software": "software_audit",
}
var AuditKinds = []string{"ssh", "accounts", "persistence", "exposure", "webshell", "system", "docker", "software"}

func (s *Service) auditKinds(id uint) []string {
	if s.Supports(id, "defense_v2") {
		return AuditKinds
	}
	return AuditKinds[:5]
}

type CheckState struct {
	Kind      string    `json:"kind"`
	CheckedAt time.Time `json:"checkedAt"`
	OK        bool      `json:"ok"`
	Result    any       `json:"result,omitempty"`
	Error     string    `json:"error,omitempty"`
}
type AuditProgress struct {
	Kind  string `json:"kind"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

func (s *Service) AuditProgress(id uint) *AuditProgress {
	if v, ok := s.defenseTasks.Load(id); ok {
		x := v.(AuditProgress)
		return &x
	}
	return nil
}

// 页面关掉也继续。单机共享手动、定时、MCP 三个入口的互斥，避免多次并发扫盘。
func (s *Service) StartDefenseAudit(id uint, kind string) error {
	if !s.Online(id) || !s.Supports(id, "audit") {
		return errors.New("audit.offline")
	}
	kinds := s.auditKinds(id)
	if kind != "all" {
		if !slices.Contains(kinds, kind) {
			return errors.New("audit.kind")
		}
		kinds = []string{kind}
	}
	if _, busy := s.defenseTasks.LoadOrStore(id, AuditProgress{Kind: kinds[0], Total: len(kinds)}); busy {
		return errors.New("audit.busy")
	}
	go s.runAudits(id, kinds)
	return nil
}
func (s *Service) runAudits(id uint, kinds []string) {
	defer s.defenseTasks.Delete(id)
	for i, kind := range kinds {
		if !s.Online(id) {
			break
		}
		s.defenseTasks.Store(id, AuditProgress{Kind: kind, Done: i, Total: len(kinds)})
		if _, err := s.runAudit(id, kind); err != nil {
			slog.Warn("主机巡检未完成", "host", id, "kind", kind, "err", err)
		}
	}
}
func (s *Service) Audit(hostID uint, kind string) (any, error) {
	if !s.Online(hostID) || !s.Supports(hostID, "audit") || !slices.Contains(s.auditKinds(hostID), kind) {
		return nil, errors.New("audit.unavailable")
	}
	if _, busy := s.defenseTasks.LoadOrStore(hostID, AuditProgress{Kind: kind, Total: 1}); busy {
		return nil, errors.New("audit.busy")
	}
	defer s.defenseTasks.Delete(hostID)
	return s.runAudit(hostID, kind)
}
func (s *Service) runAudit(id uint, kind string) (any, error) {
	var binding model.SshHost
	if err := s.db.Select("id", "agent_id").First(&binding, id).Error; err != nil {
		return nil, err
	}
	timeout := 45 * time.Second
	if kind == "webshell" {
		timeout = 150 * time.Second
	}
	res, err := s.Exec(id, AuditCommands[kind], nil, timeout)
	var payload agentproto.AuditResult
	if err == nil {
		switch {
		case !res.OK:
			err = errors.New(firstLine(res.Error + res.Output))
		case json.Unmarshal([]byte(res.Output), &payload) != nil || payload.Findings == nil:
			err = errors.New("audit.invalid")
		}
	}
	if err == nil {
		legacy := payload.State == ""
		payload.Assess()
		if legacy && payload.State == "complete" {
			payload.State = "legacy"
		}
	}
	if saveErr := s.saveCheck(binding, kind, payload, err); saveErr != nil || err != nil {
		return nil, errors.Join(err, saveErr)
	}
	return payload, nil
}

// 同一个事务内复核绑定，并写入快照、历史和新增风险。若事件入库失败，
// 不前移比较基准，否则下次巡检会把未记录的风险当成旧项跳过。
func (s *Service) saveCheck(binding model.SshHost, kind string, payload agentproto.AuditResult, failure error) error {
	row := model.HostCheck{HostID: binding.ID, Kind: kind, CheckedAt: time.Now(), OK: failure == nil}
	state := "failed"
	if failure != nil {
		row.Error = failure.Error()
	} else {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		row.Result = string(data)
		state = payload.State
	}
	var accepted []Event
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var current model.SshHost
		if err := tx.Select("id", "agent_id").First(&current, binding.ID).Error; err != nil {
			return err
		}
		if current.AgentID != binding.AgentID {
			return errors.New("audit.binding")
		}
		// 最近一次检查仍要如实显示失败；新增风险只和上一次有结果的巡检比较。
		var prev model.DefenseCheck
		if row.OK {
			if err := tx.Select("result").Where("host_id = ? AND kind = ? AND state <> ?", binding.ID, kind, "failed").
				Order("id DESC").Limit(1).Find(&prev).Error; err != nil {
				return err
			}
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "host_id"}, {Name: "kind"}}, DoUpdates: clause.AssignmentColumns([]string{"checked_at", "ok", "result", "error"})}).Create(&row).Error; err != nil {
			return err
		}
		if err := tx.Create(&model.DefenseCheck{HostID: binding.ID, Kind: kind, State: state, Result: row.Result, Error: row.Error, CreatedAt: row.CheckedAt}).Error; err != nil {
			return err
		}
		if !row.OK {
			return nil
		}
		var old agentproto.AuditResult
		if prev.Result != "" {
			_ = json.Unmarshal([]byte(prev.Result), &old)
		}
		seen := map[agentproto.Finding]bool{}
		for _, f := range old.Findings {
			seen[f] = true
		}
		var changes []Event
		for _, f := range payload.Findings {
			if f.ID == "" || seen[f] || (f.Risk != "warn" && f.Risk != "critical") {
				continue
			}
			seen[f] = true
			changes = append(changes, Event{Kind: "baseline", Severity: f.Risk, Path: f.Source, Evidence: map[string]any{"rule": f.ID, "value": f.Value, "expected": f.Expected, "kind": kind, "access": f.Access, "digest": f.Digest}})
		}
		var err error
		accepted, err = s.insertDefenseEvents(tx, current, changes, nil)
		return err
	})
	if err == nil {
		s.publishDefenseEvents(binding.ID, accepted)
	}
	return err
}
func (s *Service) LatestChecks(hostID uint) map[string]CheckState {
	var rows []model.HostCheck
	if err := s.db.Where("host_id = ?", hostID).Find(&rows).Error; err != nil {
		slog.Warn("读取主机检查失败", "err", err)
		return nil
	}
	out := make(map[string]CheckState, len(rows))
	for _, r := range rows {
		var payload any
		if r.Result != "" {
			if err := json.Unmarshal([]byte(r.Result), &payload); err != nil {
				r.OK = false
				r.Error = "audit.invalid"
			}
		}
		out[r.Kind] = CheckState{Kind: r.Kind, CheckedAt: r.CheckedAt, OK: r.OK, Result: payload, Error: r.Error}
	}
	return out
}
func (s *Service) StartAuditScheduler(every time.Duration) {
	if every <= 0 {
		return
	}
	go func() {
		time.Sleep(5 * time.Minute)
		for {
			s.auditAllOnline()
			time.Sleep(every)
		}
	}()
}
func (s *Service) auditAllOnline() {
	var hosts []model.SshHost
	if err := s.db.Where("local = ? OR local IS NULL", false).Find(&hosts).Error; err != nil {
		slog.Warn("定时主机防御检查读取主机失败", "err", err)
		return
	}
	for _, h := range hosts {
		if !s.Online(h.ID) || !s.Supports(h.ID, "audit") {
			continue
		}
		kinds := s.auditKinds(h.ID)
		if _, busy := s.defenseTasks.LoadOrStore(h.ID, AuditProgress{Kind: kinds[0], Total: len(kinds)}); !busy {
			s.runAudits(h.ID, kinds)
		}
	}
}

type Remediation struct {
	Action    string    `json:"action"`
	Kind      string    `json:"kind"`
	Index     int       `json:"index"`
	CheckedAt time.Time `json:"checkedAt"`
	ID        string    `json:"id"`
	Confirm   bool      `json:"confirm"`
}

// 只允许按最新检查的序号选择处置对象，浏览器不能提供文件名、权限或脚本。
func (s *Service) DefenseAction(id uint, r Remediation) (any, error) {
	if !s.Supports(id, "defense_v2") || !s.Online(id) {
		return nil, errors.New("action.offline")
	}
	params := map[string]any{"action": r.Action, "confirm": r.Confirm}
	var source string
	if r.Action != "list" && !r.Confirm {
		return nil, errors.New("action.confirm")
	}
	if r.Action != "list" {
		if _, busy := s.defenseTasks.LoadOrStore(id, AuditProgress{Kind: r.Kind, Total: 1}); busy {
			return nil, errors.New("audit.busy")
		}
		defer s.defenseTasks.Delete(id)
	}
	switch r.Action {
	case "list":
	case "restore":
		params["id"] = r.ID
	case "permissions", "quarantine":
		var rec model.HostCheck
		if err := s.db.Where("host_id=? AND kind=? AND ok=?", id, r.Kind, true).First(&rec).Error; err != nil {
			return nil, err
		}
		var audit agentproto.AuditResult
		if !r.CheckedAt.Equal(rec.CheckedAt) || json.Unmarshal([]byte(rec.Result), &audit) != nil || r.Index < 0 || r.Index >= len(audit.Findings) {
			return nil, errors.New("action.stale")
		}
		f := audit.Findings[r.Index]
		if f.Fix != r.Action {
			return nil, errors.New("action.invalid")
		}
		source = f.Source
		params["source"] = source
		params["value"] = f.Value
		params["digest"] = f.Digest
	default:
		return nil, errors.New("action.invalid")
	}
	res, err := s.Exec(id, "defense_action", params, 30*time.Second)
	if err == nil && !res.OK {
		err = fmt.Errorf("%s", res.Output)
	}
	if r.Action == "list" {
		if err != nil {
			return nil, err
		}
		var list []map[string]any
		err = json.Unmarshal([]byte(res.Output), &list)
		return list, err
	}
	ev := Event{Kind: "remediation", Severity: "info", Action: r.Action, Path: source, Evidence: map[string]any{"id": r.ID, "ok": err == nil}}
	if err != nil {
		ev.Severity = "warn"
		ev.Evidence["error"] = err.Error()
	} else {
		ev.Evidence["id"] = res.Output
	}
	if e := s.storeDefenseEvents(id, []Event{ev}); e != nil {
		return nil, errors.Join(e, err)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": res.Output, "ok": true}, nil
}
