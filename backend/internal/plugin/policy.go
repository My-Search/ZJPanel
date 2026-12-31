package plugin

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/idna"

	"zjpanel/backend/internal/model"
)

// nil 表示沿用能力范围，非 nil 的空列表表示全部拒绝。禁止 omitempty 混淆两者。
type ResourceScope struct {
	Hosts   []uint   `json:"hosts"`
	Domains []string `json:"domains"`
	Events  []string `json:"events"`
}

func (s *ResourceScope) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if len(fields) != 3 || fields["hosts"] == nil || fields["domains"] == nil || fields["events"] == nil {
		return fs.ErrInvalid
	}
	type plain ResourceScope
	return json.Unmarshal(data, (*plain)(s))
}

func parseScope(raw string) (ResourceScope, error) {
	var s ResourceScope
	if raw == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return s, err
	}
	err := s.normalize()
	return s, err
}

func normalizeDomain(host string) (string, error) {
	h, err := idna.Lookup.ToASCII(strings.TrimSpace(host))
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if err != nil || h == "" || len(h) > 253 || strings.Contains(h, "..") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return "", fs.ErrInvalid
	}
	return h, nil
}

func (s *ResourceScope) normalize() error {
	if len(s.Hosts) > 4096 || len(s.Domains) > 256 || len(s.Events) > 256 || slices.Contains(s.Hosts, 0) {
		return fs.ErrInvalid
	}
	for i, d := range s.Domains {
		n, err := normalizeDomain(d)
		if err != nil {
			return err
		}
		s.Domains[i] = n
	}
	for _, event := range s.Events {
		if event == "" || len(event) > 128 || strings.ContainsAny(event, "* \n\r\t") {
			return fs.ErrInvalid
		}
	}
	slices.Sort(s.Hosts)
	s.Hosts = slices.Compact(s.Hosts)
	slices.Sort(s.Domains)
	s.Domains = slices.Compact(s.Domains)
	slices.Sort(s.Events)
	s.Events = slices.Compact(s.Events)
	return nil
}

func (s ResourceScope) checkURL(u *url.URL) error {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return fs.ErrPermission
	}
	if s.Domains == nil {
		return nil
	}
	h, err := normalizeDomain(u.Hostname())
	if err != nil || !slices.Contains(s.Domains, h) {
		return errors.New("permissions: domain")
	}
	return nil
}

func (c *ctxImpl) allowHost(id uint) bool {
	return c.rt == nil || c.rt.bundle == nil || id != 0 && (c.rt.scope.Hosts == nil || slices.Contains(c.rt.scope.Hosts, id))
}

// 只改变恢复开关不重启。范围变化重建已运行实例，使在途页面、旧订阅和继承连接全部失效。
// 新限制先落库；若重载失败也绝不能恢复范围更宽的旧实例。
func (m *Manager) UpdatePolicy(id, digest string, scope ResourceScope, autoRestart bool) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if m.stopped || !ValidID(id) || m.isBuiltin(id) || digest == "" {
		return fs.ErrInvalid
	}
	if err := scope.normalize(); err != nil {
		return err
	}
	var rec model.PluginRecord
	if err := m.db.Where("plugin_id = ? AND package_digest = ?", id, digest).First(&rec).Error; err != nil {
		return err
	}
	old, err := parseScope(rec.ResourceScope)
	if err != nil {
		return err
	}
	before, _ := json.Marshal(old)
	after, _ := json.Marshal(scope)
	if err = m.db.Model(&rec).Updates(map[string]any{"resource_scope": string(after), "manual_restart": !autoRestart}).Error; err != nil {
		return err
	}
	if r := m.recoveries[id]; !autoRestart && r != nil && r.timer != nil {
		m.cancelRecovery(id)
		m.setStatus(id, RuntimeStatus{State: "crashed", Retries: r.attempts})
	}
	if rt := m.current(id); rt != nil && string(before) != string(after) {
		defer m.refreshMenus()
		if err = m.release(rt); err == nil {
			err = m.activate(id)
		}
		if err != nil {
			m.blockDependents(id)
			return err
		}
	}
	return nil
}
