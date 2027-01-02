package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/inheritedmcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin/worker"
)

// 只允许 OnInit 声明扩展点。声明、挂载、对外可用分开：半途失败时没有回调可执行。
type contributions struct {
	mu     sync.Mutex
	sealed bool
	mount  []func() error
	remove []func()
}

func (c *contributions) declare(f func() error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.sealed {
		c.mount = append(c.mount, f)
	}
}
func (c *contributions) seal() []func() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sealed = true
	f := c.mount
	c.mount = nil
	return f
}

// 仅原生插件可持有跨停用阶段的在途任务；第三方进程停用时必须退出。
type drainer interface {
	BeginDrain(allowRunning bool) (<-chan struct{}, bool)
}

func (m *Manager) isDraining(id string) bool {
	m.mu.RLock()
	done := m.draining[id]
	m.mu.RUnlock()
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

func (m *Manager) current(id string) *runtime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.running[id]
}

// StartAll 不把加载失败当作用户停用。旧包没有绑定摘要，不会静默获取任何权限。
func (m *Manager) StartAll() {
	m.recoverPackages()
	var recs []model.PluginRecord
	if err := m.db.Find(&recs).Error; err != nil {
		slog.Error("读取插件失败", "err", err)
		return
	}
	pending := map[string]bool{}
	for id := range m.builtins {
		pending[id] = true
	}
	for _, r := range recs {
		if r.Enabled {
			pending[r.PluginID] = true
		} else {
			delete(pending, r.PluginID)
		}
	}
	for len(pending) > 0 {
		before := len(pending)
		for id := range pending {
			wait := false
			if !m.isBuiltin(id) && ValidID(id) {
				if mf, e := loadManifest(m.extDir(id)); e == nil {
					for dep := range mf.Dependencies {
						if pending[dep] {
							wait = true
						}
					}
				}
			}
			if wait {
				continue
			}
			delete(pending, id)
			if err := m.Enable(id); err != nil {
				slog.Error("插件启动失败", "id", id, "err", err)
			}
		}
		if len(pending) == before {
			for id := range pending {
				m.logFor(id).add("dependency cycle")
			}
			break
		}
	}
}

func (m *Manager) Enable(id string) error {
	m.ops.Lock()
	if m.current(id) == nil {
		m.cancelRecovery(id)
	}
	err := m.activate(id)
	if err == nil {
		m.resumeDependents()
		m.refreshMenus()
	}
	m.ops.Unlock()
	if err == nil {
		m.bus.Publish("plugin.enabled", map[string]any{"id": id})
	}
	return err
}

// start 只在 ops 内调用。新设置与启用记录在初始化成功后一次提交；失败无需猜测要写回哪些旧值。
func (m *Manager) start(id string, change *versionChange, changes settingValues) (err error) {
	if !ValidID(id) || id == "core" || id == "builtin" {
		return fmt.Errorf("plugin id: %q", id)
	}
	if m.stopped {
		return errors.New("plugin manager stopped")
	}
	if m.isDraining(id) {
		return i18n.E("plugin.admin.error.draining", nil)
	}
	if m.current(id) != nil {
		return errors.New("插件已在运行")
	}
	logs := m.logFor(id)
	initializing := false
	rt := &runtime{id: id, logs: logs, started: time.Now()}
	rt.lifetime, rt.stop = context.WithCancel(context.Background())
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("OnInit panic: %v", v)
		}
		if err != nil {
			if rt.imcp != nil {
				err = errors.Join(err, m.release(rt))
			} else {
				rt.stop()
			}
			if initializing {
				err = &initFailure{err}
			}
			logs.add("start: " + err.Error())
		}
	}()
	if ctor, ok := m.builtins[id]; ok {
		rt.p = ctor()
		rt.manifest = &Manifest{Meta: rt.p.Meta(), APIVersion: 1}
	} else {
		var rec model.PluginRecord
		var b *bundle
		if change != nil {
			b, rec = change.next, change.record
		} else {
			b, err = readBundle(m.extDir(id))
			if err != nil {
				return err
			}
			if err = m.db.Where("plugin_id = ?", id).First(&rec).Error; err != nil {
				return err
			}
			if rec.ApprovedDigest != b.digest || rec.PackageDigest != b.digest {
				return i18n.E("plugin.admin.error.approval_required", nil)
			}
		}
		if b.mf.ID != id {
			return fmt.Errorf("plugin id: %s != %s", id, b.mf.ID)
		}
		if err = m.checkDependencies(b.mf); err != nil {
			return err
		}
		rt.scope, err = parseScope(rec.ResourceScope)
		if err != nil {
			return err
		}
		rt.instance = pkg.RandomHex(16)
		rt.bundle = b
		rt.manifest = b.mf
		rt.p = worker.New(rt.lifetime, b.mf.Meta, b.code, func(e error) { m.workerFailed(rt, e) })
	}
	rt.ctx = &ctxImpl{mgr: m, id: id, rt: rt, pending: changes, replaceSettings: change != nil}
	if rt.ctx.pending == nil {
		rt.ctx.pending = settingValues{}
	}
	rt.imcp = inheritedmcp.New(id, rt.manifest.Name, filepath.Join(m.cfg.DataDir, "plugins-data", id), m.mcp)
	initializing = true
	if err = rt.p.OnInit(rt.ctx); err != nil {
		return fmt.Errorf("OnInit: %w", err)
	}
	for _, mount := range rt.seal() {
		if err = mount(); err != nil {
			return err
		}
	}
	initializing = false
	rt.ctx.settingsMu.Lock()
	defer rt.ctx.settingsMu.Unlock()
	err = m.db.Transaction(func(tx *gorm.DB) error {
		if change != nil {
			return change.commit(tx, true, rt.ctx.pending)
		}
		rec := model.PluginRecord{PluginID: id, Name: rt.manifest.Name, Version: rt.manifest.Version, Builtin: rt.bundle == nil, Enabled: true, Verified: true, InstalledAt: time.Now()}
		columns := []string{"name", "version", "builtin", "enabled", "verified", "fallback_id"}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "plugin_id"}}, DoUpdates: clause.AssignmentColumns(columns)}).Create(&rec).Error; err != nil {
			return err
		}
		return saveValues(tx, rt.ctx.pending)
	})
	if err != nil {
		return err
	}
	rt.ctx.pending = nil
	rt.ctx.replaceSettings = false
	m.mu.Lock()
	delete(m.status, id)
	m.running[id] = rt
	rt.active.Store(true)
	m.mu.Unlock()
	rt.imcp.Start()
	logs.add("started " + rt.manifest.Version)
	return nil
}

// 被依赖方升级时仍在运行，必须沿新依赖向下查找回边，不能只比较直接依赖的版本。
func (m *Manager) checkDependencies(mf *Manifest) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := map[string]bool{}
	var check func(*Manifest) error
	check = func(current *Manifest) error {
		if seen[current.ID] {
			return nil
		}
		seen[current.ID] = true
		for id, want := range current.Dependencies {
			if id == mf.ID {
				return fmt.Errorf("dependency cycle: %s → %s", current.ID, id)
			}
			rt := m.running[id]
			if rt == nil || !satisfies(rt.manifest.Version, want) {
				return &dependencyFailure{id, want}
			}
			if err := check(rt.manifest); err != nil {
				return err
			}
		}
		return nil
	}
	return check(mf)
}

func (m *Manager) checkDependents(id, newVersion string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, rt := range m.running {
		if want, ok := rt.manifest.Dependencies[id]; ok && (newVersion == "" || !satisfies(newVersion, want)) {
			return fmt.Errorf("dependency: %s → %s %s", rt.id, id, want)
		}
	}
	return nil
}

func (m *Manager) Disable(id string) error {
	m.ops.Lock()
	err := m.disable(id)
	m.ops.Unlock()
	if err == nil {
		m.bus.Publish("plugin.disabled", map[string]any{"id": id})
	}
	return err
}
func (m *Manager) disable(id string) error {
	if !ValidID(id) {
		return fmt.Errorf("plugin id: %s", id)
	}
	if err := m.checkDependents(id, ""); err != nil {
		return err
	}
	res := m.db.Model(&model.PluginRecord{}).Where("plugin_id = ?", id).Update("enabled", false)
	if res.Error != nil {
		return res.Error
	}
	m.cancelRecovery(id)
	if rt := m.current(id); rt != nil {
		return m.release(rt)
	}
	if res.RowsAffected == 0 {
		return errors.New("插件未运行")
	}
	return nil
}

// release 是停用、退出、重载、异常退出和初始化回滚共用的唯一出口。
func (m *Manager) release(rt *runtime) error { return m.releaseFor(rt, true) }
func (m *Manager) releaseFor(rt *runtime, allowRunning bool) error {
	if d, ok := rt.p.(drainer); ok {
		done, ready := d.BeginDrain(allowRunning)
		if !ready {
			return i18n.E("plugin.admin.error.busy", nil)
		}
		if allowRunning {
			m.mu.Lock()
			m.draining[rt.id] = done
			m.mu.Unlock()
		} else {
			<-done
		}
	}
	rt.seal()
	m.mu.Lock()
	rt.active.Store(false)
	delete(m.running, rt.id)
	m.mu.Unlock()
	// 已进入 SettingSet 的写操作必须在升级读取迁移源、重载或卸载之前提交。
	rt.health.mu.Lock()
	rt.health.mu.Unlock() // 已进入诊断写入的回调先结束，卸载才可清理记录。
	rt.ctx.settingsMu.Lock()
	rt.stop()
	rt.ctx.settingsMu.Unlock()
	for i := len(rt.remove) - 1; i >= 0; i-- {
		rt.remove[i]()
	}
	rt.imcp.Stop()
	m.mcp.UnregisterByOwner(rt.id)
	m.dns.UnregisterByOwner(rt.id)
	m.tgt.UnregisterByOwner(rt.id)
	done := make(chan error, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- fmt.Errorf("OnShutdown panic: %v", v)
			}
		}()
		rt.p.OnShutdown()
		done <- nil
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(8 * time.Second):
		err = errors.New("OnShutdown timeout")
	}
	if err != nil {
		rt.logs.add(err.Error())
	} else {
		rt.logs.add("stopped")
	}
	return err
}

// StopAll 不修改用户的启用偏好，依赖者先于被依赖的插件退出。
func (m *Manager) StopAll() {
	if m.autoStop != nil {
		m.autoOnce.Do(func() { close(m.autoStop) })
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.stopped = true
	for id := range m.recoveries {
		m.cancelRecovery(id)
	}
	for len(m.running) > 0 {
		before := len(m.running)
		for id, rt := range m.running {
			if m.checkDependents(id, "") == nil {
				if err := m.release(rt); err != nil {
					slog.Warn("插件停止失败", "id", id, "err", err)
				}
			}
		}
		if len(m.running) == before {
			// 防止异常依赖图让整个面板无法退出。
			for id, rt := range m.running {
				slog.Warn("无法按依赖顺序停止插件", "id", id, "err", m.release(rt))
			}
			break
		}
	}
}

type logBuffer struct {
	mu    sync.Mutex
	lines []string
}

func (m *Manager) logFor(id string) *logBuffer {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logs[id] == nil {
		m.logs[id] = &logBuffer{}
	}
	return m.logs[id]
}
func (l *logBuffer) add(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(msg) > 1024 {
		msg = msg[:1024]
	}
	if len(l.lines) == 100 {
		l.lines = l.lines[1:]
	}
	l.lines = append(l.lines, time.Now().UTC().Format(time.RFC3339)+" "+msg)
}
func (m *Manager) Logs(id string) []string {
	m.mu.RLock()
	l := m.logs[id]
	m.mu.RUnlock()
	if l == nil {
		return []string{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.lines...)
}
