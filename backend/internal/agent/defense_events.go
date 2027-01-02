package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/model"
)

func (s *Service) SetDefenseHooks(country func(string) string, notify func(uint, string)) {
	s.defenseGeo = country
	s.defenseNotify = notify
}

func (s *Service) LoginSessions(id uint) ([]map[string]string, error) {
	if !s.Online(id) || !s.Supports(id, "defense_v2") {
		return nil, errors.New("sessions.unavailable")
	}
	r, err := s.Exec(id, "defense_sessions", nil, 10*time.Second)
	if err != nil {
		return nil, err
	}
	if !r.OK {
		return nil, errors.New(r.Output)
	}
	var sessions []map[string]string
	err = json.Unmarshal([]byte(r.Output), &sessions)
	return sessions, err
}
func (s *Service) recordManualBan(id uint, ip string, seconds int, kind string) {
	if err := s.storeDefenseEvents(id, []Event{{UID: randomHex(16), Kind: kind, IP: ip, Severity: "info", Evidence: map[string]any{"seconds": seconds}}}); err != nil {
		slog.Warn("记录人工封禁操作失败", "host", id, "err", err)
	}
}

type DefenseReport struct {
	agentproto.DefenseHealth
	ReceivedAt time.Time `json:"receivedAt"`
	Status     string    `json:"status"`
}

func (s *Service) DefenseReport(id uint) DefenseReport {
	if local, err := s.hostLocal(id); err == nil && local {
		return s.localDefenseReport(id)
	}
	if !s.Online(id) {
		return DefenseReport{Status: "offline"}
	}
	v, ok := s.defenseReports.Load(id)
	if !ok {
		return DefenseReport{Status: "unknown"}
	}
	r := v.(DefenseReport)
	if time.Since(r.ReceivedAt) > 45*time.Second {
		r.Status = "stale"
	}
	return r
}

func (s *Service) receiveDefenseHealth(id uint, value any) {
	var r DefenseReport
	b, err := json.Marshal(value)
	if err != nil || json.Unmarshal(b, &r.DefenseHealth) != nil {
		return
	}
	r.ReceivedAt = time.Now()
	r.Status = "ready"
	old, _ := s.defenseReports.Load(id)
	prev, _ := old.(DefenseReport)
	monitorFailed := func(m agentproto.MonitorStatus) bool {
		return m.State != "disabled" && (m.Failed > 0 || m.State == "stale" || m.State == "error" || m.State == "partial" || m.State == "ready" && m.Checked == 0)
	}
	started := func(state string) bool { return state == "ready" || state == "disabled" || state == "polling" }
	switch {
	case !r.Persisted || r.Hash == "" || r.Error != "" || r.Lost > 0:
		r.Status = "degraded"
	case !r.Enabled:
		r.Status = "disabled"
	case r.LogStatus == "error" || r.LogStatus == "partial" || r.BanStatus == "error" || monitorFailed(r.Files) || monitorFailed(r.Processes):
		r.Status = "degraded"
	case r.LogStatus != "ready" || r.Source == "" || !started(r.Files.State) || !started(r.Processes.State) || !started(r.BanStatus):
		r.Status = "starting"
	}
	s.defenseReports.Store(id, r)
	if r.Status == "degraded" && prev.Status != "degraded" {
		if err := s.storeDefenseEvents(id, []Event{{UID: randomHex(16), Kind: "health", Severity: "warn", Evidence: map[string]any{"source": r.Source, "log": r.LogStatus, "ban": r.BanStatus, "lost": r.Lost, "policy": r.Persisted, "files": r.Files.State, "processes": r.Processes.State}}}); err != nil {
			slog.Warn("记录主机防御异常失败", "err", err)
		}
	}
}

var defenseCategories = map[string]string{
	"ssh_bruteforce": "login", "ssh_breakin": "login", "ssh_login": "login", "ssh_failed": "login", "ssh_sources": "login", "ssh_accounts": "login", "ssh_slow": "login",
	"file_created": "files", "file_changed": "files", "file_removed": "files", "web_hit": "files",
	"process_anomaly": "process", "process_privilege": "process", "new_listener": "exposure",
	"health": "health", "baseline": "baseline", "manual_ban": "ban", "manual_unban": "ban", "remediation": "action",
	"hp_ssh_login": "honeypot", "hp_ssh_session": "honeypot", "hp_http_hit": "honeypot", "hp_auto_ban": "honeypot", "hp_ssh_unlock": "honeypot", "hp_ssh_relock": "honeypot",
}

func (s *Service) acceptDefenseBatch(id uint, msg map[string]any) error {
	b, err := json.Marshal(msg["events"])
	if err != nil {
		return err
	}
	var events []Event
	if len(str(msg["batch"])) != 32 || json.Unmarshal(b, &events) != nil || len(events) == 0 || len(events) > 32 {
		return errors.New("invalid defense batch")
	}
	for _, e := range events {
		if len(e.UID) != 32 {
			return errors.New("invalid defense uid")
		}
	}
	return s.ingestDefenseEvents(id, events)
}

// 离线重传可能在停用后才抵达。保留原始记录（尤其是发生过的封禁），
// 但不能重新打开告警、发通知或触发 AI。手动处置和只读巡检不走这条入口。
func (s *Service) ingestDefenseEvents(id uint, events []Event) error {
	view, err := s.DefensePolicy(id, "host", false)
	if err != nil {
		return err
	}
	return s.persistDefenseEvents(id, events, &view.Effective)
}

func realtimeEnabled(p *HostDefensePolicy, kind string) bool {
	if p == nil {
		return true
	}
	if defenseCategories[kind] == "honeypot" {
		return p.Honeypot != nil && p.Honeypot.Enabled
	}
	if !p.Enabled {
		return false
	}
	switch defenseCategories[kind] {
	case "login":
		return securityEventKinds[kind] || p.LoginAudit
	case "files":
		return p.Files
	case "process", "exposure":
		return p.Processes
	case "honeypot":
		return p.Honeypot != nil && p.Honeypot.Enabled
	}
	return false
}

func classifyLogin(tx *gorm.DB, rec *model.DefenseEvent, evidence map[string]any) error {
	// 新来源只是一条线索。常用来源免新来源提示，但不能因此抹掉认证记录。
	if rec.Kind != "ssh_login" || evidence["trusted"] == true {
		return nil
	}
	for _, q := range []struct{ col, value, key string }{{"ip", rec.IP, "newSource"}, {"country", rec.Country, "newCountry"}, {"method", rec.Method, "newMethod"}} {
		if q.value == "" || q.value == "-" {
			continue
		}
		var count int64
		if err := tx.Model(&model.DefenseEvent{}).Where("host_id = ? AND agent_id = ? AND kind = 'ssh_login' AND user = ? AND "+q.col+" = ?", rec.HostID, rec.AgentID, rec.User, q.value).Limit(1).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			evidence[q.key] = true
			if rec.Severity == "info" {
				rec.Severity = "warn"
			}
		}
	}
	if fp, _ := evidence["fingerprint"].(string); fp != "" {
		var count int64
		if err := tx.Model(&model.DefenseEvent{}).Where("host_id=? AND agent_id=? AND kind='ssh_login' AND user=? AND instr(evidence,?)>0", rec.HostID, rec.AgentID, rec.User, fp).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			evidence["newKey"] = true
			if rec.Severity == "info" {
				rec.Severity = "warn"
			}
		}
	}
	return nil
}

func (s *Service) storeDefenseEvents(hostID uint, events []Event) error {
	return s.persistDefenseEvents(hostID, events, nil)
}

func (s *Service) persistDefenseEvents(hostID uint, events []Event, policy *HostDefensePolicy) error {
	var accepted []Event
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var host model.SshHost
		if err := tx.Select("id", "agent_id").First(&host, hostID).Error; err != nil {
			return err
		}
		var err error
		accepted, err = s.insertDefenseEvents(tx, host, events, policy)
		return err
	})
	if err == nil {
		s.publishDefenseEvents(hostID, accepted)
	}
	return err
}

func (s *Service) insertDefenseEvents(tx *gorm.DB, host model.SshHost, events []Event, policy *HostDefensePolicy) ([]Event, error) {
	hostID := host.ID
	var accepted []Event
	for _, e := range events {
		category, ok := defenseCategories[e.Kind]
		if !ok {
			category = "other"
		}
		if e.Time.IsZero() {
			e.Time = time.Now()
		}
		if e.Severity == "warning" {
			e.Severity = "warn"
		}
		if e.Evidence == nil {
			e.Evidence = map[string]any{}
		}
		if e.DetailParams != nil {
			e.Evidence["params"] = e.DetailParams
		}
		r := model.DefenseEvent{HostID: hostID, AgentID: host.AgentID, UID: e.UID, Kind: e.Kind, Time: e.Time.UTC(), Category: category, Severity: e.Severity, IP: e.IP, User: e.User, Path: e.Path, Process: e.Process, Method: e.Method, Action: e.Action, Count: max(1, e.Count)}
		if r.IP != "" && s.defenseGeo != nil {
			r.Country = s.defenseGeo(r.IP)
		}
		live := realtimeEnabled(policy, e.Kind)
		if live {
			if err := classifyLogin(tx, &r, e.Evidence); err != nil {
				return nil, err
			}
		} else {
			e.Evidence["archivedWhileDisabled"] = true
		}
		e.Severity = r.Severity
		switch {
		case !live:
			r.State = "recorded"
		case r.Action == "banned":
			r.State = "auto"
		case r.Severity == "info":
			r.State = "recorded"
		default:
			r.State = "open"
		}
		b, err := json.Marshal(e.Evidence)
		if err != nil {
			return nil, err
		}
		r.Evidence = string(b)
		res := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "host_id"}, {Name: "uid"}}, DoNothing: true}).Create(&r)
		if res.Error != nil {
			return nil, res.Error
		}
		if live && res.RowsAffected > 0 {
			e.ID = 0
			e.Evidence["eventId"] = r.ID
			accepted = append(accepted, e)
		}
	}
	return accepted, nil
}

// 事务成功后才广播，重发时不能重复通知或启动 AI 会话。
func (s *Service) publishDefenseEvents(hostID uint, accepted []Event) {
	for _, e := range accepted {
		if e.Kind == "ssh_failed" || e.Kind == "ssh_login" && e.Severity == "info" {
			continue
		}
		s.EmitEvent(hostID, e)
		if (e.Severity == "critical" || e.Kind == "health" || e.Kind == "ssh_login" || e.Kind == "hp_auto_ban" || strings.HasPrefix(e.Kind, "hp_ssh")) && s.defenseNotify != nil {
			key := fmt.Sprintf("%d:%s", hostID, e.Kind)
			last, _ := s.defenseNotified.Load(key)
			if at, ok := last.(time.Time); !ok || time.Since(at) > 10*time.Minute {
				s.defenseNotified.Store(key, time.Now())
				s.defenseNotify(hostID, e.Kind)
			}
		}
		if e.Severity == "critical" && !securityEventKinds[e.Kind] && s.bus != nil {
			s.bus.Publish("host.defense", map[string]any{"hostId": hostID, "kind": e.Kind, "severity": e.Severity, "ip": e.IP, "user": e.User, "path": e.Path, "process": e.Process, "evidence": e.Evidence})
		}
	}
}

type DefenseFilter struct {
	Category, Kind, State, Severity, Q string
	Page, Limit                        int
	From, To                           time.Time
}
type DefensePage struct {
	Items []model.DefenseEvent `json:"items"`
	Total int64                `json:"total"`
}

func (s *Service) DefenseEvents(id uint, f DefenseFilter) (DefensePage, error) {
	var page DefensePage
	db := s.db.Model(&model.DefenseEvent{})
	if id != 0 {
		db = db.Where("host_id = ?", id)
	}
	if f.Category == "ban" {
		db = db.Where("category = ? OR action = ?", "ban", "banned")
	} else if f.Category != "" {
		db = db.Where("category = ?", f.Category)
	}
	if f.Kind != "" {
		db = db.Where("kind = ?", f.Kind)
	}
	if f.State == "pending" {
		db = db.Where("state IN ?", []string{"open", "investigating", "auto", "verify"})
	} else if f.State != "" {
		db = db.Where("state = ?", f.State)
	}
	if f.Severity != "" {
		db = db.Where("severity = ?", f.Severity)
	}
	if !f.From.IsZero() {
		db = db.Where("time >= ?", f.From.UTC())
	}
	if !f.To.IsZero() {
		db = db.Where("time <= ?", f.To.UTC())
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		db = db.Where("instr(ip,?)>0 OR instr(user,?)>0 OR instr(path,?)>0 OR instr(process,?)>0", q, q, q, q)
	}
	if err := db.Count(&page.Total).Error; err != nil {
		return page, err
	}
	limit := min(100, max(1, f.Limit))
	err := db.Order("time desc,id desc").Offset((max(1, min(f.Page, 100000)) - 1) * limit).Limit(limit).Find(&page.Items).Error
	return page, err
}

type DefenseDetail struct {
	Event       model.DefenseEvent    `json:"event"`
	History     []model.DefenseAction `json:"history"`
	Related     []model.DefenseEvent  `json:"related"`
	Web         []model.WafHit        `json:"web"`
	Hosts       int                   `json:"hosts"`
	First       time.Time             `json:"first"`
	Last        time.Time             `json:"last"`
	Occurrences int64                 `json:"occurrences"`
	Chain       bool                  `json:"chain"`
}

func (s *Service) DefenseDetail(id, eventID uint) (DefenseDetail, error) {
	var d DefenseDetail
	if err := s.db.Where("host_id = ? AND id = ?", id, eventID).Take(&d.Event).Error; err != nil {
		return d, err
	}
	if err := s.db.Where("host_id = ? AND event_id = ?", id, eventID).Order("id").Find(&d.History).Error; err != nil {
		return d, err
	}
	e := d.Event
	since, until := e.Time.Add(-30*time.Minute), e.Time.Add(30*time.Minute)
	q := s.db.Where("time BETWEEN ? AND ?", since, until)
	if e.IP != "" {
		q = q.Where("ip=? OR (host_id=? AND agent_id=? AND severity IN ('warn','critical'))", e.IP, id, e.AgentID)
		if err := s.db.Select("time,ip,site,category,action,rule_id,count").Where("ip = ? AND time BETWEEN ? AND ?", e.IP, since, until).Order("time desc").Limit(30).Find(&d.Web).Error; err != nil {
			return d, err
		}
	} else {
		q = q.Where("host_id = ? AND agent_id = ? AND severity IN ('warn','critical')", id, e.AgentID)
	}
	if err := q.Where("id <> ?", eventID).Order("time desc,id desc").Limit(100).Find(&d.Related).Error; err != nil {
		return d, err
	}
	d.First = e.Time
	d.Last = e.Time
	d.Occurrences = 1
	hosts := map[uint]bool{id: true}
	var loginAt, changedAt time.Time
	for _, r := range append(slices.Clone(d.Related), e) {
		hosts[r.HostID] = true
		if r.HostID != id || r.AgentID != e.AgentID {
			continue
		}
		if r.ID != e.ID && r.Kind == e.Kind && r.IP == e.IP && r.Path == e.Path && r.Process == e.Process && r.User == e.User {
			d.Occurrences++
			if r.Time.Before(d.First) {
				d.First = r.Time
			}
			if r.Time.After(d.Last) {
				d.Last = r.Time
			}
		}
		if r.Kind == "ssh_breakin" && (loginAt.IsZero() || r.Time.Before(loginAt)) {
			loginAt = r.Time
		}
		if (r.Category == "files" || r.Category == "process") && r.Time.After(changedAt) {
			changedAt = r.Time
		}
	}
	d.Chain = !loginAt.IsZero() && changedAt.After(loginAt)
	d.Hosts = len(hosts)
	return d, nil
}

func (s *Service) ReviewDefense(id, eventID uint, state, note string) error {
	if !slices.Contains([]string{"investigating", "verify", "resolved", "ignored", "false_positive", "open"}, state) || len(note) > 2048 {
		return errors.New("invalid review")
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.DefenseEvent{}).Where("host_id=? AND id=?", id, eventID).Update("state", state)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return tx.Create(&model.DefenseAction{HostID: id, EventID: eventID, Action: state, Note: strings.TrimSpace(note)}).Error
	})
}

func (s *Service) CleanupDefense(id uint, rebind bool) {
	s.defenseReports.Delete(id)
	if !s.db.Migrator().HasTable(&model.DefenseEvent{}) {
		return
	}
	for _, table := range []any{&model.DefenseCheck{}, &model.DefenseAction{}, &model.DefenseEvent{}} {
		if rebind {
			if _, ok := table.(*model.DefenseCheck); !ok {
				continue
			}
		}
		if err := s.db.Where("host_id = ?", id).Delete(table).Error; err != nil {
			slog.Warn("删除主机防御记录失败", "err", err)
		}
	}
	if !rebind {
		s.db.Where("scope = ?", fmt.Sprintf("host:%d", id)).Delete(&model.DefenseRevision{})
	}
}

func (s *Service) StartDefenseMaintenance() {
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		var cleaned time.Time
		for now := range tick.C {
			if now.Sub(cleaned) > time.Hour {
				for _, m := range []any{&model.DefenseAction{}, &model.DefenseEvent{}, &model.DefenseCheck{}} {
					if err := s.db.Where("created_at < ?", now.Add(-90*24*time.Hour)).Delete(m).Error; err != nil {
						slog.Warn("清理安全历史失败", "err", err)
					}
				}
				cleaned = now
			}
			// 分组、同机网站目录改变，或上次下发失败，均按实际回报自动收敛。
			s.defenseReports.Range(func(k, v any) bool {
				id := k.(uint)
				if !s.Online(id) {
					return true
				}
				r := v.(DefenseReport)
				if p, err := s.DefensePolicy(id, "host", false); err == nil && (p.Hash != r.Hash || !r.Persisted || r.Error != "") {
					s.PushDefensePolicy(id)
				}
				return true
			})
		}
	}()
}
