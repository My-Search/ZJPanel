package portforward

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zjpanel/backend/internal/i18n"
)

const stateVersion = 2

type persistedState struct {
	Version         int    `json:"version"`
	Revision        int64  `json:"revision"`
	AppliedRevision int64  `json:"appliedRevision"`
	Specs           []Spec `json:"specs"`
}

// listenerFailure 记录某个展开后的 listener 未能 bind 的原因。
// 不能因为单条协议失败回滚整批：both 允许 TCP 生效、UDP 失败并显示为 partial。
type listenerFailure struct {
	Key         string
	MappingID   uint
	Error       string
	ProcessName string
	PID         int
	Conflict    bool
}

type mappingCounters struct {
	active   atomic.Int64
	bytesIn  atomic.Uint64
	bytesOut atomic.Uint64
}

// Manager 管理一组 listener，并保证 apply 的原子性与 revision 语义。
// 本机模式与 Agent 模式都直接持有该对象；差异只在 Backend 适配层。
type Manager struct {
	mu              sync.Mutex
	workers         map[string]*worker
	revision        int64
	appliedRevision int64
	applied         bool
	statePath       string
	syncer          AllowSyncer
	counters        map[uint]*mappingCounters
	specs           map[uint]Spec
	failed          map[string]listenerFailure
	resolve         func(netip.Addr) netip.Addr
	dialerMu        sync.RWMutex
	dialer          ConnDialer
	eventMu         sync.Mutex
	eventAt         map[string]time.Time
	reporter        func(Event)
}

func NewManager(statePath string, syncer AllowSyncer) *Manager {
	return &Manager{
		workers:   map[string]*worker{},
		statePath: statePath,
		syncer:    syncer,
		counters:  map[uint]*mappingCounters{},
		specs:     map[uint]Spec{},
		failed:    map[string]listenerFailure{},
		eventAt:   map[string]time.Time{},
		dialer:    DirectDialer{},
		resolve: func(a netip.Addr) netip.Addr {
			return a
		},
	}
}

// SetDialer 注入上游拨号实现：默认本机直连，跨主机转发时换成中继拨号器。
// 已存在的 listener 不重建，新连接立即使用新拨号器。
func (m *Manager) SetDialer(d ConnDialer) {
	if d == nil {
		return
	}
	m.dialerMu.Lock()
	m.dialer = d
	m.dialerMu.Unlock()
}

func (m *Manager) connDialer() ConnDialer {
	m.dialerMu.RLock()
	d := m.dialer
	m.dialerMu.RUnlock()
	if d != nil {
		return d
	}
	return DirectDialer{Resolve: m.resolve}
}

// SetResolver 允许 Agent 在拨号前把云厂商元数据地址替换为拒绝地址。
func (m *Manager) SetResolver(fn func(netip.Addr) netip.Addr) {
	if fn != nil {
		m.resolve = fn
	}
}

func (m *Manager) resolveTarget(addr netip.Addr) netip.Addr {
	if m.resolve == nil {
		return addr
	}
	return m.resolve(addr)
}

// SetReporter 注入运行期事件接收器（本机接面板事件总线，远程接 Agent WS）。
func (m *Manager) SetReporter(fn func(Event)) {
	m.eventMu.Lock()
	m.reporter = fn
	m.eventMu.Unlock()
}

// emitEvent 按「事件类型 + 映射」做 1 分钟节流，避免目标不可达时刷爆事件流。
func (m *Manager) emitEvent(kind string, mappingID uint, detail string) {
	if m == nil {
		return
	}
	key := fmt.Sprintf("%s/%d", kind, mappingID)
	now := time.Now()
	m.eventMu.Lock()
	if last, ok := m.eventAt[key]; ok && now.Sub(last) < time.Minute {
		m.eventMu.Unlock()
		return
	}
	m.eventAt[key] = now
	fn := m.reporter
	m.eventMu.Unlock()
	if fn != nil {
		fn(Event{Kind: kind, MappingID: mappingID, Detail: detail})
	}
}

// Restore 从磁盘恢复上次已成功应用的配置；启动失败不回滚，保留错误供面板展示。
func (m *Manager) Restore(ctx context.Context) error {
	if m.statePath == "" {
		return nil
	}
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("读取端口转发状态失败: %w", err)
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("解析端口转发状态失败: %w", err)
	}
	applied := st.AppliedRevision
	if st.Version < 2 || applied == 0 {
		// v1 状态没有单独的 appliedRevision，按已全部应用处理（原先只在成功时落盘）。
		applied = st.Revision
	}
	specs := make([]Spec, 0, len(st.Specs))
	for _, s := range st.Specs {
		s = NormalizeSpec(s)
		if s.ID == 0 || !s.Enabled {
			continue
		}
		if err := ValidateSpec(s); err != nil {
			slog.Warn("恢复端口转发配置校验失败", "id", s.ID, "err", err)
			continue
		}
		specs = append(specs, s)
	}
	m.mu.Lock()
	m.revision = st.Revision
	m.appliedRevision = applied
	m.applied = false
	m.specs = map[uint]Spec{}
	m.failed = map[string]listenerFailure{}
	m.mu.Unlock()
	// force=true 允许从备份恢复的低 revision 覆盖；逐 listener 失败会记录到 Status。
	if _, err := m.Apply(ctx, st.Revision, specs, true); err != nil {
		slog.Warn("恢复端口转发监听部分失败", "err", err)
		// Apply 已把 appliedRevision 保持为旧值，Status 会显示 failed/partial。
	}
	return nil
}

// Apply 应用全量期望列表。返回的 Status 始终反映当前真实监听状态。
func (m *Manager) Apply(ctx context.Context, revision int64, specs []Spec, force bool) (Status, error) {
	if revision < 0 {
		return Status{}, fmt.Errorf("revision 不能为负数")
	}
	normalized := make([]Spec, 0, len(specs))
	for _, s := range specs {
		s = NormalizeSpec(s)
		if err := ValidateSpec(s); err != nil {
			return Status{}, fmt.Errorf("配置校验失败（id=%d）: %w", s.ID, err)
		}
		normalized = append(normalized, s)
	}
	if err := validateNoConflict(normalized); err != nil {
		return Status{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if !force {
		if revision < m.revision {
			return m.statusLocked(), fmt.Errorf("旧 revision 被拒绝: %d < %d", revision, m.revision)
		}
		if m.applied && revision == m.revision && m.fullyAppliedLocked() {
			return m.statusLocked(), nil
		}
	}

	oldSpecs := m.specs
	desired := make(map[string]Spec, len(normalized))
	for _, s := range normalized {
		for _, key := range s.ListenerKeys() {
			desired[key] = s
		}
	}
	toBind := make(map[string]Spec, len(desired))
	for key, spec := range desired {
		toBind[key] = spec
	}

	// 1. 目标热更新：监听参数不变时只替换 target 指针，避免断流。
	for key, w := range m.workers {
		ns, ok := desired[key]
		if !ok {
			continue
		}
		if !needsRebuild(w.spec(), ns) && !(force && w.state() != StateListening) {
			w.updateTarget(ns)
			delete(toBind, key)
		}
	}

	// 2. 需要重建的旧 listener 先停；新旧端口相同，必须先释放 bind。
	for key := range toBind {
		if w := m.workers[key]; w != nil {
			w.close()
			delete(m.workers, key)
		}
	}
	// 3. 已不在期望列表里的 listener 停掉。
	for key, w := range m.workers {
		if _, ok := desired[key]; !ok {
			w.close()
			delete(m.workers, key)
		}
	}

	// 4. 逐 listener bind：单个协议失败不回滚其他监听器；both 可返回 partial。
	bound := map[string]*worker{}
	failures := map[string]listenerFailure{}
	bindKeys := make([]string, 0, len(toBind))
	for key := range toBind {
		bindKeys = append(bindKeys, key)
	}
	sort.Strings(bindKeys)
	for _, key := range bindKeys {
		spec := toBind[key]
		w := newWorker(m, spec, key)
		if err := w.bind(); err != nil {
			failures[key] = newListenerFailure(key, spec, err)
			w.close()
			continue
		}
		bound[key] = w
	}
	for _, w := range bound {
		w.start()
		m.workers[w.key] = w
	}

	m.specs = make(map[uint]Spec, len(normalized))
	for _, s := range normalized {
		m.specs[s.ID] = s
	}
	m.failed = failures
	m.revision = revision
	if len(failures) == 0 && m.allDesiredListeningLocked() {
		m.appliedRevision = revision
		m.applied = true
	} else {
		// 失败时保留旧 appliedRevision：面板会看到 sync_required，重试仍走同一 revision。
		m.applied = false
		if len(failures) > 0 {
			// 尽力恢复失败协议的旧监听实例，避免地址变更失败后业务直接中断。
			m.restoreFailedLocked(oldSpecs, failures)
		}
	}

	if err := m.persistLocked(); err != nil {
		return m.statusLocked(), fmt.Errorf("持久化端口转发状态失败: %w", err)
	}
	// 防火墙放行是「附加动作」：监听器已经建立，放行规则同步失败不应把整条映射判为失败
	// （Windows 上 netsh 语法/权限问题会让数据面完全不可用）。失败只记事件，由面板提示用户。
	if err := m.syncAllowsLocked(ctx); err != nil {
		slog.Warn("端口转发防火墙放行同步失败（数据面仍可用）", "err", err)
		m.emitEvent("portfwd.firewall_sync_failed", 0, i18n.L("portforward.event.firewall_sync_failed", map[string]any{"error": err.Error()}))
	}
	if len(failures) > 0 {
		return m.statusLocked(), summarizeFailures(failures)
	}
	return m.statusLocked(), nil
}

func newListenerFailure(key string, spec Spec, err error) listenerFailure {
	f := listenerFailure{
		Key:       key,
		MappingID: spec.ID,
		Error:     err.Error(),
		Conflict:  IsAddrInUse(err),
	}
	if !f.Conflict {
		return f
	}
	network := "tcp"
	if protocolOfKey(key) == ProtoUDP {
		network = "udp"
	}
	owner := DiagnoseConflictOwner(spec.ListenPort, network)
	if owner.Message != "" {
		f.Error = owner.Message
	}
	f.ProcessName = owner.ProcessName
	f.PID = owner.PID
	return f
}

func summarizeFailures(failures map[string]listenerFailure) error {
	keys := make([]string, 0, len(failures))
	for key := range failures {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	msgs := make([]string, 0, len(keys))
	for _, key := range keys {
		msgs = append(msgs, key+": "+failures[key].Error)
	}
	return fmt.Errorf("端口转发部分监听器失败: %s", strings.Join(msgs, "；"))
}

// restoreFailedLocked 只恢复失败协议对应的旧监听，不把已成功切换的协议重新拉回旧端口。
func (m *Manager) restoreFailedLocked(oldSpecs map[uint]Spec, failures map[string]listenerFailure) {
	for _, f := range failures {
		old, ok := oldSpecs[f.MappingID]
		if !ok || !old.Enabled {
			continue
		}
		proto := protocolOfKey(f.Key)
		for _, oldKey := range old.ListenerKeys() {
			if protocolOfKey(oldKey) != proto {
				continue
			}
			if _, exists := m.workers[oldKey]; exists {
				continue
			}
			w := newWorker(m, old, oldKey)
			if err := w.bind(); err != nil {
				slog.Warn("端口转发回滚失败", "key", oldKey, "err", err)
				w.close()
				continue
			}
			w.start()
			m.workers[oldKey] = w
		}
	}
}

func (m *Manager) allDesiredListeningLocked() bool {
	for _, spec := range m.specs {
		if !spec.Enabled {
			continue
		}
		for _, key := range spec.ListenerKeys() {
			if _, bad := m.failed[key]; bad {
				return false
			}
			w := m.workers[key]
			if w == nil || w.state() != StateListening {
				return false
			}
		}
	}
	return true
}

func (m *Manager) fullyAppliedLocked() bool {
	if !m.applied || m.appliedRevision != m.revision {
		return false
	}
	return m.allDesiredListeningLocked()
}

func (m *Manager) Status(ctx context.Context) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked(), nil
}

func (m *Manager) statusLocked() Status {
	desired := map[string]Spec{}
	for _, spec := range m.specs {
		if !spec.Enabled {
			continue
		}
		for _, key := range spec.ListenerKeys() {
			desired[key] = spec
		}
	}
	keys := make([]string, 0, len(desired)+len(m.workers))
	for key := range desired {
		keys = append(keys, key)
	}
	for key := range m.workers {
		if _, ok := desired[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	st := Status{
		Revision:        m.revision,
		AppliedRevision: m.appliedRevision,
		Listeners:       make([]ListenerStatus, 0, len(keys)),
	}
	enabled, failed, listening, pending := len(desired), 0, 0, 0
	for _, key := range keys {
		spec, isDesired := desired[key]
		if !isDesired {
			// 失败后保留的旧端口实例：展示出来便于排查，但不计入期望状态。
			if w := m.workers[key]; w != nil {
				st.Listeners = append(st.Listeners, w.status())
			}
			continue
		}
		if f, bad := m.failed[key]; bad {
			ls := ListenerStatus{
				Key: key, MappingID: spec.ID, State: StateFailed,
				Error: f.Error, ProcessName: f.ProcessName, PID: f.PID, Conflict: f.Conflict,
			}
			if w := m.workers[key]; w != nil {
				ws := w.status()
				ls.ActiveConns, ls.BytesIn, ls.BytesOut = ws.ActiveConns, ws.BytesIn, ws.BytesOut
			}
			st.Listeners = append(st.Listeners, ls)
			failed++
			if st.LastError == "" {
				st.LastError = f.Error
			}
			continue
		}
		w := m.workers[key]
		if w == nil {
			pending++
			st.Listeners = append(st.Listeners, ListenerStatus{
				Key: key, MappingID: spec.ID, State: StatePending,
			})
			continue
		}
		ls := w.status()
		st.Listeners = append(st.Listeners, ls)
		switch ls.State {
		case StateFailed:
			failed++
			if st.LastError == "" {
				st.LastError = ls.Error
			}
		case StateListening:
			listening++
		default:
			pending++
		}
	}
	switch {
	case enabled == 0:
		st.Status = StatusDisabled
	case failed > 0 && listening > 0:
		st.Status = StatusPartial
	case failed > 0:
		st.Status = StatusFailed
	case pending > 0:
		st.Status = StatePending
	case listening == enabled:
		st.Status = StatusActive
	default:
		st.Status = StatePending
	}
	return st
}

// Stop 停止全部 listener（面板/Agent 退出时调用）。
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, w := range m.workers {
		w.close()
		delete(m.workers, key)
	}
	m.failed = map[string]listenerFailure{}
	m.applied = false
}

// SyncAllows 根据当前真实监听状态重新生成并下发 pf_allow 规则。
func (m *Manager) SyncAllows(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.syncAllowsLocked(ctx)
}

func (m *Manager) syncAllowsLocked(ctx context.Context) error {
	if m.syncer == nil {
		return nil
	}
	active := map[string]bool{}
	for _, spec := range m.specs {
		if !spec.Enabled {
			continue
		}
		for _, key := range spec.ListenerKeys() {
			if _, bad := m.failed[key]; bad {
				continue
			}
			if w := m.workers[key]; w != nil && w.state() == StateListening {
				active[key] = true
			}
		}
	}
	rules := BuildAllowRulesActive(m.specs, active)
	return m.syncer.SyncPortForwardAllows(ctx, rules)
}

func (m *Manager) persistLocked() error {
	if m.statePath == "" {
		return nil
	}
	st := persistedState{Version: stateVersion, Revision: m.revision, AppliedRevision: m.appliedRevision}
	for _, s := range m.specs {
		if s.Enabled {
			st.Specs = append(st.Specs, s)
		}

	}
	sort.Slice(st.Specs, func(i, j int) bool { return st.Specs[i].ID < st.Specs[j].ID })
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0o755); err != nil {
		return err
	}
	// 原子替换：先写临时文件，避免掉电留下半截 JSON。
	tmp := m.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.statePath)
}

func (m *Manager) countersFor(id uint) *mappingCounters {
	if id == 0 {
		return &mappingCounters{}
	}
	c := m.counters[id]
	if c == nil {
		c = &mappingCounters{}
		m.counters[id] = c
	}
	return c
}

func (m *Manager) snapshotCounters(id uint) (int, uint64, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.countersFor(id)
	return int(c.active.Load()), c.bytesIn.Load(), c.bytesOut.Load()
}

func validateNoConflict(specs []Spec) error {
	for i := range specs {
		for j := i + 1; j < len(specs); j++ {
			if specs[i].ListenPort != specs[j].ListenPort {
				continue
			}
			if !protocolsIntersect(specs[i].Protocol, specs[j].Protocol) {
				continue
			}
			if listenAddrConflict(specs[i].ListenAddr, specs[j].ListenAddr) {
				return fmt.Errorf("配置内监听冲突: %s:%d", specs[i].ListenAddr, specs[i].ListenPort)
			}
		}
	}
	return nil
}

// BuildAllowRules 把启用中的映射转换成 nftables 内核态放行规则。
// 关键点：0.0.0.0 只生成 IPv4 规则；:: 双栈按来源地址族拆分；绝不让裸
// tcp dport 同时放行 IPv4/IPv6。
func BuildAllowRules(specs map[uint]Spec) []AllowRule {
	return buildAllowRules(specs, nil)
}

// BuildAllowRulesActive 只为真实进入 listening 的 listener 生成放行规则。
// 不能按期望配置放行：bind 失败的端口可能正被其他进程占用，放行会把那个服务暴露出去。
func BuildAllowRulesActive(specs map[uint]Spec, active map[string]bool) []AllowRule {
	return buildAllowRules(specs, active)
}

func buildAllowRules(specs map[uint]Spec, active map[string]bool) []AllowRule {
	ids := make([]int, 0, len(specs))
	for id := range specs {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	var out []AllowRule
	for _, id := range ids {
		s := specs[uint(id)]
		if !s.Enabled {
			continue
		}
		sources, _ := parsedSources(s.SourceCIDRs)
		var protocols []string
		switch s.Protocol {
		case ProtoUDP:
			protocols = []string{"udp"}
		case ProtoBoth:
			protocols = []string{"tcp", "udp"}
		default:
			protocols = []string{"tcp"}
		}
		_, family, _ := parseListenAddr(s.ListenAddr)
		switch {
		case family == 4:
			out = appendAllow(out, protocols, s, sources, 4, active)
		case isWildcardV6(s.ListenAddr):
			// :: 双栈：按来源地址族拆分，避免 :: 规则顺带放行 IPv4。
			out = appendAllow(out, protocols, s, sources, 6, active)
			out = appendAllow(out, protocols, s, sources, 4, active)
		default:
			out = appendAllow(out, protocols, s, sources, 6, active)
		}
	}
	return out
}

func appendAllow(out []AllowRule, protocols []string, s Spec, sources []sourceEntry, family int, active map[string]bool) []AllowRule {
	var familySources []string
	for _, src := range sources {
		if src.Family == family {
			familySources = append(familySources, src.Text)
		}
	}
	// 配了来源但该地址族一条都不匹配：不要生成“放行全部”的规则。
	if len(sources) > 0 && len(familySources) == 0 {
		return out
	}
	for _, proto := range protocols {
		if active != nil && !active[listenerKey(Protocol(proto), s.ListenAddr, s.ListenPort)] {
			continue
		}
		out = append(out, AllowRule{
			NfProto:    fmt.Sprintf("ipv%d", family),
			Proto:      proto,
			ListenAddr: s.ListenAddr,
			Port:       s.ListenPort,
			Sources:    familySources,
		})
	}
	return out
}

// TargetStore 用 atomic.Pointer 保存 netip.AddrPort，支持目标热更新。
type TargetStore struct {
	p atomic.Pointer[netip.AddrPort]
}

func (t *TargetStore) Store(ap netip.AddrPort) {
	v := ap
	t.p.Store(&v)
}

func (t *TargetStore) Load() netip.AddrPort {
	if p := t.p.Load(); p != nil {
		return *p
	}
	return netip.AddrPort{}
}

func hashState(specs []Spec) string {
	sort.Slice(specs, func(i, j int) bool { return specs[i].ID < specs[j].ID })
	raw, _ := json.Marshal(specs)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
