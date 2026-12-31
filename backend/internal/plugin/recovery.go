package plugin

import (
	"errors"
	"fmt"
	"time"

	"zjpanel/backend/internal/model"
)

// recovery 的读写和定时器回调都受 ops 保护。timer 身份阻止旧回调操作已重装的同名插件。
type recovery struct {
	timer    *time.Timer
	attempts int
	waiting  bool
}

const maxRestarts = 3

type initFailure struct{ error }

func (e *initFailure) Unwrap() error { return e.error }

type dependencyFailure struct{ id, want string }

func (e *dependencyFailure) Error() string { return fmt.Sprintf("dependency: %s %s", e.id, e.want) }

func (m *Manager) cancelRecovery(id string) {
	if r := m.recoveries[id]; r != nil && r.timer != nil {
		r.timer.Stop()
	}
	delete(m.recoveries, id)
	m.setStatus(id, RuntimeStatus{})
}

// 只有真正进入初始化/挂载后失败才自动回退。缺少依赖或尚未授权不执行任何版本。
func (m *Manager) activate(id string) error {
	err := m.start(id, nil, nil)
	if err == nil || m.current(id) != nil || !ValidID(id) || m.isBuiltin(id) {
		return err
	}
	var rec model.PluginRecord
	if e := m.db.Where("plugin_id = ?", id).First(&rec).Error; e != nil {
		return err
	}
	var initErr *initFailure
	var dep *dependencyFailure
	switch {
	case rec.FallbackID != 0 && errors.As(err, &initErr):
		if e := m.restoreVersion(rec, rec.FallbackID, "", true); e != nil {
			m.setStatus(id, RuntimeStatus{State: "failed"})
			m.record(id, "version", "rollback_failed")
			return errors.Join(err, fmt.Errorf("rollback: %w", e))
		}
		m.record(id, "version", "auto_rollback")
		m.setStatus(id, RuntimeStatus{State: "rolled_back"})
		return fmt.Errorf("%w; previous version restored", err)
	case rec.Enabled && errors.As(err, &dep):
		m.waitFor(id, dep.id)
	default:
		m.setStatus(id, RuntimeStatus{State: "failed"})
		m.record(id, "start", "failed")
	}
	return err
}

func (m *Manager) waitFor(id, dependency string) {
	m.cancelRecovery(id)
	m.recoveries[id] = &recovery{waiting: true}
	m.setStatus(id, RuntimeStatus{State: "blocked", BlockedBy: dependency})
	m.logFor(id).add("dependency unavailable: " + dependency)
	m.record(id, "dependency", dependency)
}

// 先关闭整条链的入口，再从叶节点开始清理。即使某个 OnShutdown 较慢，旧工具引用也已失效。
func (m *Manager) blockDependents(id string) {
	seen := map[string]bool{id: true}
	var order []*runtime
	var visit func(string)
	visit = func(parent string) {
		for child, rt := range m.running {
			if _, ok := rt.manifest.Dependencies[parent]; !ok || seen[child] {
				continue
			}
			seen[child] = true
			rt.active.Store(false)
			visit(child)
			order = append(order, rt)
		}
	}
	visit(id)
	for _, rt := range order {
		_ = m.release(rt)
		m.waitFor(rt.id, id)
	}
}

func (m *Manager) workerFailed(rt *runtime, cause error) {
	m.ops.Lock()
	defer m.ops.Unlock()
	if m.stopped || m.current(rt.id) != rt {
		return
	}
	rt.active.Store(false)
	rt.logs.add(cause.Error())
	m.blockDependents(rt.id)
	_ = m.release(rt)
	m.record(rt.id, "worker", "exited")
	r := m.recoveries[rt.id]
	// 短时间反复崩溃也计入同一轮，不能每次初始化成功就重置重试预算。
	if r == nil || time.Since(rt.started) >= time.Minute {
		r = &recovery{}
	}
	m.recoveries[rt.id] = r
	m.scheduleRestart(rt.id, r)
	m.refreshMenus()
}

func (m *Manager) scheduleRestart(id string, r *recovery) {
	var rec model.PluginRecord
	if m.db.Where("plugin_id = ?", id).First(&rec).Error != nil || !rec.Enabled || rec.ManualRestart || r.attempts >= maxRestarts {
		m.setStatus(id, RuntimeStatus{State: "crashed", Retries: r.attempts})
		if r.attempts >= maxRestarts {
			m.record(id, "worker", "exhausted")
		}
		return
	}
	delay := m.restartDelay << r.attempts
	at := time.Now().Add(delay)
	m.setStatus(id, RuntimeStatus{State: "restarting", Retries: r.attempts, RetryAt: &at})
	r.timer = time.AfterFunc(delay, func() {
		m.ops.Lock()
		defer m.ops.Unlock()
		if m.stopped || m.recoveries[id] != r || m.current(id) != nil {
			return
		}
		r.timer = nil
		var live model.PluginRecord
		if m.db.Where("plugin_id = ?", id).First(&live).Error != nil || !live.Enabled || live.ManualRestart || live.ApprovedDigest != live.PackageDigest {
			m.setStatus(id, RuntimeStatus{State: "crashed", Retries: r.attempts})
			return
		}
		r.attempts++
		m.logFor(id).add(fmt.Sprintf("restart %d/%d", r.attempts, maxRestarts))
		if err := m.activate(id); err != nil {
			if m.recoveries[id] == r {
				m.scheduleRestart(id, r)
			}
			return
		}
		m.record(id, "worker", "restarted")
		m.resumeDependents()
		m.refreshMenus()
	})
}

// 只恢复因依赖中断而停下的实例。每轮至少移除一个等待项，多个上游依赖须同时满足。
func (m *Manager) resumeDependents() {
	for {
		progress := false
		for id, r := range m.recoveries {
			if !r.waiting {
				continue
			}
			var rec model.PluginRecord
			if err := m.db.Where("plugin_id = ?", id).First(&rec).Error; err != nil {
				continue
			}
			if !rec.Enabled {
				m.cancelRecovery(id)
				continue
			}
			mf, err := parseManifestBytes([]byte(rec.Manifest))
			if err != nil {
				continue
			}
			if err = m.checkDependencies(mf); err != nil {
				var dep *dependencyFailure
				if errors.As(err, &dep) {
					m.setStatus(id, RuntimeStatus{State: "blocked", BlockedBy: dep.id})
				}
				continue
			}
			m.cancelRecovery(id)
			if m.activate(id) == nil {
				m.record(id, "dependency", "recovered")
				progress = true
			}
		}
		if !progress {
			return
		}
	}
}

func (m *Manager) refreshMenus() {
	if m.hub != nil {
		m.hub.Broadcast("plugin-menu", []byte(`{"refresh":true}`))
	}
}
