// 主机防御：模板按整份策略继承（主机 > 组 > 全局），恢复历史也是一次新提交。
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/model"
)

const defenseSettingKey = "agent.defense"
const GlobalDefense = "global"

type HostDefensePolicy = agentproto.DefensePolicy
type SSHRules = agentproto.SSHRules

func DefaultDefensePolicy() HostDefensePolicy { return agentproto.DefaultDefensePolicy() }
func sanitizeDefensePolicy(p HostDefensePolicy) HostDefensePolicy {
	if p.SSH.WindowSecs <= 0 {
		p.SSH.WindowSecs = 600
	}
	_ = p.Normalize()
	return p
}

type PolicyVersion struct {
	model.DefenseRevision
	Value HostDefensePolicy `json:"value"`
}
type PolicyView struct {
	Effective HostDefensePolicy `json:"effective"`
	Source    string            `json:"source"`
	Scope     string            `json:"scope"`
	Template  HostDefensePolicy `json:"template"`
	Inherit   bool              `json:"inherit"`
	Version   uint              `json:"version"`
	Hash      string            `json:"hash"`
	History   []PolicyVersion   `json:"history,omitempty"`
}

func defenseScope(h model.SshHost, scope string) (string, error) {
	switch scope {
	case GlobalDefense:
		return scope, nil
	case "group":
		if h.Group != "" {
			return "group:" + h.Group, nil
		}
	case "host":
		if h.ID != 0 {
			return fmt.Sprintf("host:%d", h.ID), nil
		}
	}
	return "", errors.New("policy.scope")
}

func globalPolicy(db *gorm.DB) (HostDefensePolicy, error) {
	p := DefaultDefensePolicy()
	var rec model.Setting
	err := db.Where("`key` = ?", defenseSettingKey).First(&rec).Error
	if err == nil {
		if err = json.Unmarshal([]byte(rec.Value), &p); err != nil {
			return p, err
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return p, err
	}
	return sanitizeDefensePolicy(p), nil
}

func (s *Service) GetDefensePolicy() HostDefensePolicy {
	p, err := globalPolicy(s.db)
	if err != nil {
		slog.Warn("全局主机防御策略不可用", "err", err)
		return DefaultDefensePolicy()
	}
	return p
}

func (s *Service) DefensePolicy(id uint, scope string, history bool) (PolicyView, error) {
	var v PolicyView
	var h model.SshHost
	if err := s.db.First(&h, id).Error; err != nil {
		return v, err
	}
	key, err := defenseScope(h, scope)
	if err != nil {
		return v, err
	}
	v.Scope = key
	v.Effective, err = globalPolicy(s.db)
	if err != nil {
		return v, err
	}
	v.Source = GlobalDefense
	for _, name := range []string{GlobalDefense, "group", "host"} {
		k, e := defenseScope(h, name)
		if e != nil {
			continue
		}
		var r model.DefenseRevision
		e = s.db.Where("scope = ?", k).Order("id desc").Take(&r).Error
		if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
			return v, e
		}
		if r.ID != 0 && !r.Inherit {
			var p HostDefensePolicy
			if err = json.Unmarshal([]byte(r.Policy), &p); err != nil {
				return v, err
			}
			v.Effective = p
			v.Effective.Revision = r.ID
			v.Source = k
		}
		if k == key {
			v.Template = v.Effective
			v.Version = r.ID
			v.Inherit = k != GlobalDefense && (r.ID == 0 || r.Inherit)
		}
	}
	// 网站元数据只属于面板宿主机，绝不能把目录广播到所有远程机器。
	if h.OnPanelHost {
		var roots []string
		if err = s.db.Model(&model.Site{}).Where("type = ? AND root <> ''", "static").Order("id").Pluck("root", &roots).Error; err != nil {
			return v, err
		}
		for _, root := range roots {
			r := path.Clean(root)
			p := HostDefensePolicy{SiteRoots: []string{r}}
			if p.Normalize() == nil {
				v.Effective.SiteRoots = append(v.Effective.SiteRoots, r)
			}
		}
	}
	if err = v.Effective.Normalize(); err != nil {
		return v, err
	}
	v.Hash = v.Effective.Hash()
	if history {
		var rows []model.DefenseRevision
		if err = s.db.Where("scope = ?", key).Order("id desc").Limit(50).Find(&rows).Error; err != nil {
			return v, err
		}
		for _, r := range rows {
			item := PolicyVersion{DefenseRevision: r}
			if err = json.Unmarshal([]byte(r.Policy), &item.Value); err != nil {
				return v, err
			}
			v.History = append(v.History, item)
		}
	}
	return v, nil
}

var ErrPolicyConflict = errors.New("policy.conflict")

type PolicyChange struct {
	Scope    string            `json:"scope"`
	ScopeKey string            `json:"scopeKey"` // 防止页面打开后主机切组，原草稿被提交给另一个分组
	Version  *uint             `json:"version"`
	Inherit  bool              `json:"inherit"`
	Restore  uint              `json:"restore"`
	Policy   HostDefensePolicy `json:"policy"`
}

func (s *Service) SaveDefensePolicy(p HostDefensePolicy) (int, error) {
	return s.ChangeDefensePolicy(0, PolicyChange{Scope: GlobalDefense, Policy: p})
}

func (s *Service) ChangeDefensePolicy(id uint, in PolicyChange) (int, error) {
	var key string
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var host model.SshHost
		if id != 0 {
			if err := tx.Select("id", "group").First(&host, id).Error; err != nil {
				return err
			}
		}
		var err error
		key, err = defenseScope(host, in.Scope)
		if err != nil {
			return err
		}
		if in.ScopeKey != "" && in.ScopeKey != key {
			return ErrPolicyConflict
		}
		var latest uint
		if e := tx.Model(&model.DefenseRevision{}).Where("scope = ?", key).Select("COALESCE(MAX(id),0)").Scan(&latest).Error; e != nil {
			return e
		}
		if in.Version != nil && *in.Version != latest {
			return ErrPolicyConflict
		}
		if in.Restore > 0 {
			var old model.DefenseRevision
			if e := tx.Where("scope = ? AND id = ?", key, in.Restore).Take(&old).Error; e != nil {
				return e
			}
			in.Inherit = old.Inherit
			in.Policy = HostDefensePolicy{}
			if e := json.Unmarshal([]byte(old.Policy), &in.Policy); e != nil {
				return e
			}
		}
		if in.Inherit {
			if key == GlobalDefense {
				return errors.New("policy.scope")
			}
			in.Policy = DefaultDefensePolicy()
		}
		in.Policy.SiteRoots = nil
		in.Policy.Revision = 0
		if e := in.Policy.Normalize(); e != nil {
			return e
		}
		if latest == 0 && key == GlobalDefense {
			prev, e := globalPolicy(tx)
			if e != nil {
				return e
			}
			b, _ := json.Marshal(prev)
			if e = tx.Create(&model.DefenseRevision{Scope: key, Policy: string(b)}).Error; e != nil {
				return e
			}
		}
		b, e := json.Marshal(in.Policy)
		if e != nil {
			return e
		}
		if e = tx.Create(&model.DefenseRevision{Scope: key, Policy: string(b), Inherit: in.Inherit}).Error; e != nil {
			return e
		}
		if key == GlobalDefense {
			return tx.Save(&model.Setting{Key: defenseSettingKey, Value: string(b)}).Error
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.syncLocalHoneypot()
	if in.Scope == "host" {
		return s.PushDefensePolicy(id), nil
	}
	return s.pushDefenseGroup(strings.TrimPrefix(key, "group:"), in.Scope == "group"), nil
}

// 同一主机串行地重读当前期望，避免较早提交的策略在网络延迟后反向覆盖。
func (s *Service) PushDefensePolicy(id uint) int {
	if id == 0 {
		return s.pushDefenseGroup("", false)
	}
	if local, err := s.hostLocal(id); err == nil && local {
		s.syncLocalHoneypot()
		return 1
	}
	if !s.Online(id) || !s.Supports(id, "defense") {
		return 0
	}
	mu, _ := s.defenseLocks.LoadOrStore(id, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	v, err := s.DefensePolicy(id, "host", false)
	if err != nil {
		slog.Warn("读取主机防御策略失败", "host", id, "err", err)
		return 0
	}
	verified := s.Supports(id, "defense_v2")
	p := v.Effective
	// 旧 Agent 无法理解临时免封；宁可只观察也不让仍在保护期的来源被封禁。
	if !verified && len(p.Exceptions) > 0 {
		p.SSH.AutoBan = false
	}
	if !s.Supports(id, "honeypot") {
		p.Honeypot = nil
	}
	expected := p.Hash()
	data, _ := json.Marshal(p)
	var params map[string]any
	if json.Unmarshal(data, &params) != nil {
		return 0
	}
	if verified {
		params["hash"] = expected
	}
	res, err := s.Exec(id, "defense_policy", params, 15*time.Second)
	if err != nil || res == nil || !res.OK {
		return 0
	}
	if verified {
		var ack agentproto.DefenseHealth
		if json.Unmarshal([]byte(res.Output), &ack) != nil || !ack.Persisted || ack.Hash != expected || ack.Revision != p.Revision {
			return 0
		}
	}
	return 1
}

func (s *Service) pushDefenseGroup(group string, filter bool) int {
	s.mu.Lock()
	ids := make([]uint, 0, len(s.conns))
	for id := range s.conns {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	if len(ids) == 0 {
		return 0
	}
	if filter {
		var matching []uint
		if s.db.Model(&model.SshHost{}).Where("id IN ? AND `group` = ?", ids, group).Pluck("id", &matching).Error != nil {
			return 0
		}
		ids = matching
	}
	jobs := make(chan uint, len(ids))
	done := make(chan int, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)
	for range min(8, len(ids)) {
		go func() {
			for id := range jobs {
				done <- s.PushDefensePolicy(id)
			}
		}()
	}
	n := 0
	for range ids {
		n += <-done
	}
	return n
}
