// Package panel 实现端口转发的面板控制面：DB 期望状态、revision 对账、
// 本机/远程 Backend 路由、事件与列表视图。
//
// 数据面不在这里：TCP/UDP 转发核心在父包 portforward，远程由 zjagent 执行。
package panel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
)

type BackendFactory func(hostID uint, local bool) (portforward.Backend, error)

var (
	ErrRiskAckRequired = errors.New("该配置可能将高危内网服务暴露到公网，需要显式确认风险")
	ErrReservedPort    = errors.New("监听端口属于面板/Agent 保留端口")
	ErrHostNotFound    = errors.New("主机不存在")
	// ErrTargetAgentOffline 跨主机转发时目标主机不可用（离线 / 缺少 relay 能力）。
	ErrTargetAgentOffline = errors.New("跨主机转发的目标主机不可用")
)

type Service struct {
	db           *gorm.DB
	factory      BackendFactory
	localManager *portforward.Manager
	eventBus     *bus.Bus
	panelPort    int

	mu        sync.Mutex
	writeMu   sync.Mutex // 串行化同进程写操作，保证 revision 单调递增
	lastEvent map[string]time.Time
}

// LocalManager 返回面板进程内的端口转发 Manager（本机作为入口时由它监听）。
// boot 用它给跨主机规则注入中继拨号器。
func (s *Service) LocalManager() *portforward.Manager { return s.localManager }

func New(db *gorm.DB, local *portforward.Manager, factory BackendFactory, eventBus *bus.Bus, panelPort int) *Service {
	return &Service{
		db: db, localManager: local, factory: factory, eventBus: eventBus,
		panelPort: panelPort, lastEvent: map[string]time.Time{},
	}
}

type CreateRequest struct {
	Name                       string   `json:"name"`
	Enabled                    *bool    `json:"enabled"`
	ListenAddr                 string   `json:"listenAddr"`
	ListenPort                 int      `json:"listenPort"`
	Protocol                   string   `json:"protocol"`
	TargetAddr                 string   `json:"targetAddr"`
	TargetPort                 int      `json:"targetPort"`
	SourceCIDRs                []string `json:"sourceCidrs"`
	MaxConns                   int      `json:"maxConns"`
	ProxyProtocol              string   `json:"proxyProtocol"`
	DropExistingOnTargetChange bool     `json:"dropExistingOnTargetChange"`
	RiskAck                    bool     `json:"riskAck"`
	AllowReservedPort          bool     `json:"allowReservedPort"`
	// 跨主机（虚拟组网中继）：DstHostID > 0 时 TargetAddr 由面板按目标主机填充，
	// 客户端传入的 TargetAddr 忽略；DstAddr 是目标主机本地拨号地址（默认 127.0.0.1）。
	DstHostID uint   `json:"dstHostId"`
	DstAddr   string `json:"dstAddr"`
}

type Item struct {
	ID                         uint     `json:"id"`
	HostID                     uint     `json:"hostId"`
	Name                       string   `json:"name"`
	Enabled                    bool     `json:"enabled"`
	ListenAddr                 string   `json:"listenAddr"`
	ListenPort                 int      `json:"listenPort"`
	Protocol                   string   `json:"protocol"`
	TargetAddr                 string   `json:"targetAddr"`
	TargetPort                 int      `json:"targetPort"`
	SourceCIDRs                []string `json:"sourceCidrs"`
	MaxConns                   int      `json:"maxConns"`
	ProxyProtocol              string   `json:"proxyProtocol"`
	DropExistingOnTargetChange bool     `json:"dropExistingOnTargetChange"`
	DstHostID                  uint     `json:"dstHostId"`
	DstAddr                    string   `json:"dstAddr"`
	Relay                      bool     `json:"relay"`
	// OpenToInternet 为真：监听通配地址且未限定来源，等于对公网全开。
	// 这类映射的端口不受前置防火墙白名单约束（pf_allow 独立放行）。
	OpenToInternet bool    `json:"openToInternet"`
	Runtime        Runtime `json:"runtime"`
}

type Runtime struct {
	Status      string                       `json:"status"`
	ActiveConns int                          `json:"activeConns"`
	BytesIn     uint64                       `json:"bytesIn"`
	BytesOut    uint64                       `json:"bytesOut"`
	Listeners   []portforward.ListenerStatus `json:"listeners"`
}

type ListView struct {
	HostID          uint   `json:"hostId"`
	Local           bool   `json:"local"`
	Revision        int64  `json:"revision"`
	AppliedRevision int64  `json:"appliedRevision"`
	Status          string `json:"status"`
	LastError       string `json:"lastError,omitempty"`
	SyncRequired    bool   `json:"syncRequired"`
	MinAgentVersion string `json:"minAgentVersion"`
	Items           []Item `json:"items"`
}

const minAgentVersion = portforward.MinAgentVersion

func (s *Service) List(ctx context.Context, hostID uint) (*ListView, error) {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return nil, ErrHostNotFound
	}
	var rows []model.PortForward
	if err := s.db.Where("host_id = ?", hostID).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	view := &ListView{
		HostID: hostID, Local: h.Local,
		Revision: h.PortFwdRevision, SyncRequired: h.PortFwdSyncRequired,
		MinAgentVersion: minAgentVersion,
	}
	backend, err := s.backend(hostID, h.Local)
	if err == nil {
		st, stErr := backend.Status(ctx)
		if stErr != nil {
			view.Status = statusFromError(stErr)
			view.LastError = stErr.Error()
		} else {
			view.Status = st.Status
			view.AppliedRevision = st.AppliedRevision
			view.LastError = st.LastError
			if h.PortFwdSyncRequired && (st.Status == portforward.StatusActive || st.Status == portforward.StatusDisabled) {
				// partial/failed 保留真实状态，前端另行展示 syncRequired 标记。
				view.Status = portforward.StatusSyncRequired
			}
		}
		view.Items = mergeItems(rows, st.Listeners)
	} else {
		view.Status = portforward.StatusAgentOffline
		view.LastError = err.Error()
		view.Items = mergeItems(rows, nil)
	}
	if view.Status == "" {
		view.Status = portforward.StatusDisabled
	}
	if len(view.Items) == 0 && !view.SyncRequired {
		view.Status = portforward.StatusDisabled
	}
	return view, nil
}

func mergeItems(rows []model.PortForward, listeners []portforward.ListenerStatus) []Item {
	byID := map[uint][]portforward.ListenerStatus{}
	for _, ls := range listeners {
		byID[ls.MappingID] = append(byID[ls.MappingID], ls)
	}
	items := make([]Item, 0, len(rows))
	for _, r := range rows {
		it := Item{
			ID: r.ID, HostID: r.HostID, Name: r.Name, Enabled: r.Enabled,
			ListenAddr: r.ListenAddr, ListenPort: r.ListenPort, Protocol: r.Protocol,
			TargetAddr: r.TargetAddr, TargetPort: r.TargetPort,
			SourceCIDRs: splitSources(r.SourceCIDRs), MaxConns: r.MaxConns,
			ProxyProtocol: r.ProxyProtocol, DropExistingOnTargetChange: r.DropExistingOnTargetChange,
			DstHostID: r.DstHostID, DstAddr: r.DstAddr, Relay: r.Relay,
			OpenToInternet: r.Enabled && portforward.ListenAddrWildcard(r.ListenAddr) && portforward.AllowsAnySource(splitSources(r.SourceCIDRs)),
		}
		it.Runtime.Listeners = append([]portforward.ListenerStatus(nil), byID[r.ID]...)
		if !r.Enabled {
			it.Runtime.Status = portforward.StatusDisabled
		} else {
			for _, ls := range it.Runtime.Listeners {
				it.Runtime.ActiveConns += ls.ActiveConns
				it.Runtime.BytesIn += ls.BytesIn
				it.Runtime.BytesOut += ls.BytesOut
			}
			it.Runtime.Status = aggregateStatus(it.Runtime.Listeners)
		}
		items = append(items, it)
	}
	return items
}

func aggregateStatus(listeners []portforward.ListenerStatus) string {
	if len(listeners) == 0 {
		return portforward.StatePending
	}
	ok, failed := 0, 0
	for _, ls := range listeners {
		switch ls.State {
		case portforward.StateListening:
			ok++
		case portforward.StateFailed:
			failed++
		}
	}
	switch {
	case ok == len(listeners):
		return portforward.StatusActive
	case failed == len(listeners):
		return portforward.StatusFailed
	case ok > 0 && failed > 0:
		return portforward.StatusPartial
	default:
		return portforward.StatePending
	}
}

func (s *Service) Create(ctx context.Context, hostID uint, req CreateRequest) (*Item, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return nil, ErrHostNotFound
	}
	spec, err := s.validate(ctx, &h, req, 0, 0)
	if err != nil {
		return nil, err
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	rec := model.PortForward{
		HostID: hostID, Name: spec.Name, Enabled: enabled,
		ListenAddr: spec.ListenAddr, ListenPort: spec.ListenPort, Protocol: string(spec.Protocol),
		TargetAddr: spec.TargetAddr, TargetPort: spec.TargetPort,
		SourceCIDRs: strings.Join(spec.SourceCIDRs, ","), MaxConns: spec.MaxConns,
		ProxyProtocol: string(spec.ProxyProtocol), DropExistingOnTargetChange: spec.DropExistingOnTargetChange,
		DstHostID: req.DstHostID, DstAddr: spec.RelayDstAddr(), Relay: req.DstHostID > 0,
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&rec).Error; err != nil {
			return err
		}
		if !enabled {
			// model.PortForward.Enabled 带 default:true：GORM 在 Create 时会省略 bool 零值，
			// 让数据库默认值生效，导致「创建即停用」被存成启用。显式回写一次。
			return tx.Model(&model.PortForward{}).Where("id = ?", rec.ID).UpdateColumn("enabled", false).Error
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("创建端口转发失败: %w", err)
	}
	if err := s.bumpRevision(hostID); err != nil {
		return nil, err
	}
	if err := s.applyHost(ctx, hostID); err != nil {
		slog.Warn("端口转发已保存但应用失败", "host", hostID, "err", err)
	}
	return s.item(hostID, rec.ID)
}

func (s *Service) Update(ctx context.Context, hostID, id uint, req CreateRequest) (*Item, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return nil, ErrHostNotFound
	}
	var rec model.PortForward
	if err := s.db.First(&rec, "id = ? AND host_id = ?", id, hostID).Error; err != nil {
		return nil, fmt.Errorf("端口转发不存在")
	}
	enabled := rec.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	} else {
		req.Enabled = &enabled
	}
	existingPort := 0
	if rec.Enabled {
		existingPort = rec.ListenPort
	}
	spec, err := s.validate(ctx, &h, req, id, existingPort)
	if err != nil {
		return nil, err
	}
	rec.Name, rec.Enabled = spec.Name, enabled
	rec.ListenAddr, rec.ListenPort, rec.Protocol = spec.ListenAddr, spec.ListenPort, string(spec.Protocol)
	rec.TargetAddr, rec.TargetPort = spec.TargetAddr, spec.TargetPort
	rec.SourceCIDRs, rec.MaxConns = strings.Join(spec.SourceCIDRs, ","), spec.MaxConns
	rec.ProxyProtocol, rec.DropExistingOnTargetChange = string(spec.ProxyProtocol), spec.DropExistingOnTargetChange
	rec.DstHostID, rec.DstAddr, rec.Relay = req.DstHostID, spec.RelayDstAddr(), req.DstHostID > 0
	if err := s.db.Save(&rec).Error; err != nil {
		return nil, fmt.Errorf("保存端口转发失败: %w", err)
	}
	if err := s.bumpRevision(hostID); err != nil {
		return nil, err
	}
	if err := s.applyHost(ctx, hostID); err != nil {
		slog.Warn("端口转发已保存但应用失败", "host", hostID, "err", err)
	}
	return s.item(hostID, rec.ID)
}

func (s *Service) Toggle(ctx context.Context, hostID, id uint) (*Item, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var rec model.PortForward
	if err := s.db.First(&rec, "id = ? AND host_id = ?", id, hostID).Error; err != nil {
		return nil, fmt.Errorf("端口转发不存在")
	}
	if !rec.Enabled {
		// 停用期间允许配置冲突；重新启用必须先过与新增相同的校验。
		var h model.SshHost
		if err := s.db.First(&h, hostID).Error; err != nil {
			return nil, ErrHostNotFound
		}
		spec := specFromRecord(rec)
		spec.Enabled = true
		if err := portforward.ValidateSpec(spec); err != nil {
			return nil, err
		}
		if err := s.checkReservedPort(&h, spec.ListenPort, false); err != nil {
			return nil, err
		}
		var rows []model.PortForward
		if err := s.db.Where("host_id = ? AND id <> ? AND enabled = ?", hostID, id, true).Find(&rows).Error; err != nil {
			return nil, err
		}
		existing := make([]portforward.Spec, 0, len(rows))
		for _, r := range rows {
			existing = append(existing, specFromRecord(r))
		}
		if err := portforward.ValidateConflict(existing, spec); err != nil {
			return nil, err
		}
		if highRisk(spec) {
			return nil, fmt.Errorf("%w：请编辑该映射并勾选风险确认后再启用", ErrRiskAckRequired)
		}
	}
	rec.Enabled = !rec.Enabled
	if err := s.db.Save(&rec).Error; err != nil {
		return nil, err
	}
	if err := s.bumpRevision(hostID); err != nil {
		return nil, err
	}
	if err := s.applyHost(ctx, hostID); err != nil {
		slog.Warn("端口转发已保存但应用失败", "host", hostID, "err", err)
	}
	return s.item(hostID, rec.ID)
}

func (s *Service) Delete(ctx context.Context, hostID, id uint) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var rec model.PortForward
	if err := s.db.First(&rec, "id = ? AND host_id = ?", id, hostID).Error; err != nil {
		return fmt.Errorf("端口转发不存在")
	}
	if err := s.db.Delete(&model.PortForward{}, "id = ? AND host_id = ?", id, hostID).Error; err != nil {
		return err
	}
	if err := s.bumpRevision(hostID); err != nil {
		return err
	}
	if err := s.applyHost(ctx, hostID); err != nil {
		slog.Warn("端口转发已删除但应用失败", "host", hostID, "err", err)
	}
	return nil
}

func (s *Service) SyncHost(ctx context.Context, hostID uint) error {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return ErrHostNotFound
	}
	backend, err := s.backend(hostID, h.Local)
	if err != nil {
		return err
	}
	st, err := backend.Status(ctx)
	if err != nil {
		if errors.Is(err, portforward.ErrAgentOffline) || errors.Is(err, portforward.ErrAgentTooOld) {
			return err
		}
		return err
	}
	rev := h.PortFwdRevision
	force := h.PortFwdSyncRequired
	needBump := false
	if st.AppliedRevision > rev {
		rev = st.AppliedRevision + 1
		needBump = true
	} else if force && rev == st.AppliedRevision {
		rev = st.AppliedRevision + 1
		needBump = true
	}
	var specs []portforward.Spec
	if err := s.specsFor(hostID, &specs); err != nil {
		return err
	}
	if rev == 0 && len(specs) == 0 && !force && st.AppliedRevision == 0 && len(st.Listeners) == 0 {
		return nil
	}
	if rev == 0 {
		rev = 1
		needBump = true
	}
	if needBump {
		if err := s.updateRevision(hostID, rev); err != nil {
			return err
		}
	}
	st2, err := backend.Apply(ctx, rev, specs, force)
	if err != nil {
		s.markSyncRequired(hostID, true)
		s.reportApplyFailure(ctx, hostID, backend, err)
		return err
	}
	return s.noteApplyResult(ctx, hostID, backend, st2)
}

// ForceSync 人工「重新同步」：置 sync_required 后强制全量下发，可修复 pf_allow 丢失等漂移。
func (s *Service) ForceSync(ctx context.Context, hostID uint) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Update("port_fwd_sync_required", true).Error; err != nil {
		return err
	}
	return s.SyncHost(ctx, hostID)
}

func (s *Service) OnAgentOnline(hostID uint) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.SyncHost(ctx, hostID); err != nil {
		slog.Warn("Agent 上线端口转发对账失败", "host", hostID, "err", err)
		if !errors.Is(err, portforward.ErrAgentOffline) {
			s.markSyncRequired(hostID, true)
			s.emit("portfwd.sync_required", hostID, i18n.L("portforward.event.sync_required", map[string]any{"error": err.Error()}))
		}
	}
}

// Startup 面板启动后对账本机映射；本机无 Agent，必须主动恢复。
func (s *Service) Startup(ctx context.Context) {
	var h model.SshHost
	if err := s.db.Where("local = ?", true).First(&h).Error; err != nil {
		return
	}
	if err := s.SyncHost(ctx, h.ID); err != nil {
		slog.Warn("本机端口转发启动对账失败", "err", err)
		s.markSyncRequired(h.ID, true)
		s.emit("portfwd.sync_required", h.ID, i18n.L("portforward.event.sync_required", map[string]any{"error": err.Error()}))
	}
}

// ResyncAll 备份恢复后调用：数据库 revision 可能回退，必须让所有主机重新对账。
func (s *Service) ResyncAll(ctx context.Context) {
	var hosts []model.SshHost
	if err := s.db.Find(&hosts).Error; err != nil {
		return
	}
	for _, h := range hosts {
		_ = s.db.Model(&model.SshHost{}).Where("id = ?", h.ID).Update("port_fwd_sync_required", true).Error
		if err := s.SyncHost(ctx, h.ID); err != nil {
			slog.Warn("备份恢复后端口转发对账失败", "host", h.ID, "err", err)
			s.emit("portfwd.sync_required", h.ID, i18n.L("portforward.event.sync_required", map[string]any{"error": err.Error()}))
		}
	}
}

func (s *Service) applyHost(ctx context.Context, hostID uint) error {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return ErrHostNotFound
	}
	backend, err := s.backend(hostID, h.Local)
	if err != nil {
		return err
	}
	var specs []portforward.Spec
	if err := s.specsFor(hostID, &specs); err != nil {
		return err
	}
	st, err := backend.Apply(ctx, h.PortFwdRevision, specs, h.PortFwdSyncRequired)
	if err != nil {
		s.markSyncRequired(hostID, true)
		s.reportApplyFailure(ctx, hostID, backend, err)
		return err
	}
	return s.noteApplyResult(ctx, hostID, backend, st)
}

// noteApplyResult 区分“RPC 成功”和“监听真的全部生效”：
// Agent 返回 partial/failed 时仍要标记 sync_required，避免面板误以为已对齐。
func (s *Service) noteApplyResult(ctx context.Context, hostID uint, backend portforward.Backend, st portforward.Status) error {
	if st.Status == portforward.StatusPartial || st.Status == portforward.StatusFailed ||
		st.Status == portforward.StatePending {
		msg := st.LastError
		if msg == "" {
			msg = "端口转发监听未全部生效"
		}
		err := fmt.Errorf("%s", msg)
		s.markSyncRequired(hostID, true)
		s.reportApplyFailure(ctx, hostID, backend, err)
		return err
	}
	s.markSyncRequired(hostID, false)
	return nil
}

func (s *Service) backend(hostID uint, local bool) (portforward.Backend, error) {
	if s.factory == nil {
		return nil, fmt.Errorf("端口转发 Backend 未装配")
	}
	return s.factory(hostID, local)
}

func (s *Service) specsFor(hostID uint, out *[]portforward.Spec) error {
	var rows []model.PortForward
	if err := s.db.Where("host_id = ?", hostID).Order("id").Find(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		*out = append(*out, specFromRecord(r))
	}
	return nil
}

func specFromRecord(r model.PortForward) portforward.Spec {
	spec := portforward.Spec{
		ID: r.ID, Name: r.Name, Enabled: r.Enabled,
		ListenAddr: r.ListenAddr, ListenPort: r.ListenPort, Protocol: portforward.Protocol(r.Protocol),
		TargetAddr: r.TargetAddr, TargetPort: r.TargetPort,
		SourceCIDRs: splitSources(r.SourceCIDRs), MaxConns: r.MaxConns,
		ProxyProtocol:              portforward.ProxyProtocolVersion(r.ProxyProtocol),
		DropExistingOnTargetChange: r.DropExistingOnTargetChange,
	}
	if r.Relay && r.DstHostID > 0 {
		spec.Relay = &portforward.RelayTarget{
			HostID: r.DstHostID, DstAddr: firstNonEmpty(r.DstAddr, "127.0.0.1"), DstPort: r.TargetPort,
		}
	}
	return spec
}

func (s *Service) item(hostID, id uint) (*Item, error) {
	view, err := s.List(context.Background(), hostID)
	if err != nil {
		return nil, err
	}
	for i := range view.Items {
		if view.Items[i].ID == id {
			return &view.Items[i], nil
		}
	}
	return nil, fmt.Errorf("端口转发不存在")
}

// relayTargetAddr 返回目标主机的组网虚拟 IP，作为跨主机规则的 TargetAddr（展示与兼容用）。
func (s *Service) relayTargetAddr(dstHostID uint) string {
	var h model.SshHost
	if err := s.db.Select("mesh_ip").First(&h, dstHostID).Error; err != nil {
		return ""
	}
	return strings.TrimSpace(h.MeshIP)
}

// validateRelayTarget 跨主机规则的额外校验：
// 目标主机存在、不能是自己、必须有组网虚拟 IP，且 Agent 在线并具备 relay 能力。
func (s *Service) validateRelayTarget(src *model.SshHost, dstHostID uint) error {
	if dstHostID == src.ID {
		return fmt.Errorf("跨主机转发的目标主机不能是入口主机自身；本机转发请改用普通映射")
	}
	var dst model.SshHost
	if err := s.db.First(&dst, dstHostID).Error; err != nil {
		return fmt.Errorf("目标主机不存在")
	}
	if strings.TrimSpace(dst.MeshIP) == "" {
		return fmt.Errorf("目标主机尚未分配组网虚拟 IP，请先让其 Agent 上线")
	}
	if !dst.Local {
		if dst.AgentStatus != "online" {
			return fmt.Errorf("%w：目标主机「%s」当前离线", ErrTargetAgentOffline, dst.Name)
		}
		if !supportsRelay(dst.AgentCaps) {
			return fmt.Errorf("%w：目标主机「%s」的 Agent 缺少 relay 能力，请先升级 Agent", ErrTargetAgentOffline, dst.Name)
		}
	}
	return nil
}

// supportsRelay 判断 caps 是否含 relay；空 caps 视为不支持（需升级）。
func supportsRelay(caps string) bool {
	for _, c := range strings.Split(caps, ",") {
		if strings.TrimSpace(c) == "relay" {
			return true
		}
	}
	return false
}

func (s *Service) validate(ctx context.Context, h *model.SshHost, req CreateRequest, existingID uint, existingPort int) (portforward.Spec, error) {
	spec := portforward.Spec{
		ID: existingID, Name: req.Name, Enabled: true,
		ListenAddr: req.ListenAddr, ListenPort: req.ListenPort, Protocol: portforward.Protocol(req.Protocol),
		TargetAddr: req.TargetAddr, TargetPort: req.TargetPort,
		SourceCIDRs: req.SourceCIDRs, MaxConns: req.MaxConns,
		ProxyProtocol:              portforward.ProxyProtocolVersion(req.ProxyProtocol),
		DropExistingOnTargetChange: req.DropExistingOnTargetChange,
	}
	if req.Enabled != nil {
		spec.Enabled = *req.Enabled
	}
	if req.DstHostID > 0 {
		// 入口主机也必须有 relay 能力：跨主机规则由入口 Agent 发起中继连接，
		// 旧版 Agent 没有该能力，规则能存但运行时静默失败。本机入口由面板进程
		// 直接拨号（不经中继），所以本机不需要 relay。
		if !h.Local && h.AgentStatus == "online" && !supportsRelay(h.AgentCaps) {
			return spec, fmt.Errorf("入口主机「%s」的 Agent 缺少 relay 能力，请先升级 Agent", h.Name)
		}
		// 先校验目标主机（存在/在线/有 relay 能力），再构造目标地址：
		// 否则目标不存在时只会报「目标地址必须是 IP 字面量」，掩盖真正原因。
		if err := s.validateRelayTarget(h, req.DstHostID); err != nil {
			return spec, err
		}
		// 跨主机：目标地址由面板按目标主机的组网虚拟 IP 决定，忽略客户端 TargetAddr。
		spec.TargetAddr = s.relayTargetAddr(req.DstHostID)
		spec.Relay = &portforward.RelayTarget{
			HostID: req.DstHostID, DstAddr: strings.TrimSpace(req.DstAddr), DstPort: req.TargetPort,
		}
	}
	spec = portforward.NormalizeSpec(spec)
	if err := portforward.ValidateSpec(spec); err != nil {
		return spec, err
	}
	if !spec.Enabled {
		return spec, nil
	}
	if err := s.checkReservedPort(h, spec.ListenPort, req.AllowReservedPort || (existingPort > 0 && existingPort == spec.ListenPort)); err != nil {
		return spec, err
	}
	var rows []model.PortForward
	if err := s.db.Where("host_id = ? AND id <> ?", h.ID, existingID).Find(&rows).Error; err != nil {
		return spec, err
	}
	existing := make([]portforward.Spec, 0, len(rows))
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		existing = append(existing, portforward.Spec{
			ID: r.ID, Name: r.Name, Enabled: true,
			ListenAddr: r.ListenAddr, ListenPort: r.ListenPort,
			Protocol: portforward.Protocol(r.Protocol),
		})
	}
	if err := portforward.ValidateConflict(existing, spec); err != nil {
		return spec, err
	}
	if highRisk(spec) && !req.RiskAck {
		return spec, ErrRiskAckRequired
	}
	return spec, nil
}

func (s *Service) checkReservedPort(h *model.SshHost, port int, allow bool) error {
	if allow {
		return nil
	}
	reserved := map[int]bool{80: true, 443: true, 9000: true, 9100: true, 2022: true}
	if h.Local && s.panelPort > 0 {
		reserved[s.panelPort] = true
	}
	if reserved[port] {
		return fmt.Errorf("%w：%d（如确认要占用，请传 allowReservedPort=true）", ErrReservedPort, port)
	}
	return nil
}

var highRiskPorts = map[int]bool{22: true, 2375: true, 2376: true, 3306: true, 5432: true, 6379: true, 9000: true, 9200: true, 11211: true, 27017: true, 5672: true, 6443: true}

func highRisk(spec portforward.Spec) bool {
	if !spec.ListenAddrWildcard() {
		return false
	}
	// 显式写 0.0.0.0/0 或 ::/0 与留空等价，不能绕过高危确认。
	if !portforward.AllowsAnySource(spec.SourceCIDRs) {
		return false
	}
	return highRiskPorts[spec.TargetPort]
}

func (s *Service) bumpRevision(hostID uint) error {
	var h model.SshHost
	if err := s.db.First(&h, hostID).Error; err != nil {
		return ErrHostNotFound
	}
	return s.updateRevision(hostID, h.PortFwdRevision+1)
}

func (s *Service) updateRevision(hostID uint, rev int64) error {
	return s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Updates(map[string]any{"port_fwd_revision": rev, "port_fwd_sync_required": true}).Error
}

func (s *Service) markSyncRequired(hostID uint, required bool) {
	_ = s.db.Model(&model.SshHost{}).Where("id = ?", hostID).
		Update("port_fwd_sync_required", required).Error
}

func splitSources(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n'
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func statusFromError(err error) string {
	switch {
	case errors.Is(err, portforward.ErrAgentOffline):
		return portforward.StatusAgentOffline
	case errors.Is(err, portforward.ErrAgentTooOld):
		return portforward.StatusAgentTooOld
	default:
		return portforward.StatusFailed
	}
}

func (s *Service) reportApplyFailure(ctx context.Context, hostID uint, backend portforward.Backend, err error) {
	s.emit("portfwd.apply_failed", hostID, i18n.L("portforward.event.apply_failed", map[string]any{"error": err.Error()}))
	st, serr := backend.Status(ctx)
	if serr != nil {
		return
	}
	for _, ls := range st.Listeners {
		if ls.State != portforward.StateFailed {
			continue
		}
		kind := "portfwd.apply_failed"
		detail := i18n.L("portforward.event.apply_failed_detail", map[string]any{
			"key": ls.Key, "error": ls.Error,
		})
		if ls.ProcessName != "" || ls.Conflict {
			kind = "portfwd.listener_conflict"
			if ls.PID > 0 {
				detail = i18n.L("portforward.event.conflict_known", map[string]any{
					"key": ls.Key, "process": ls.ProcessName, "pid": ls.PID,
				})
			} else {
				detail = i18n.L("portforward.event.conflict_unknown", map[string]any{"key": ls.Key})
			}
		}
		s.emit(kind, hostID, detail)
	}
}

func (s *Service) emit(kind string, hostID uint, detail string) {
	if s.eventBus == nil {
		return
	}
	key := fmt.Sprintf("%s/%d", kind, hostID)
	s.mu.Lock()
	if last, ok := s.lastEvent[key]; ok && time.Since(last) < 5*time.Minute {
		s.mu.Unlock()
		return
	}
	s.lastEvent[key] = time.Now()
	s.mu.Unlock()
	s.eventBus.Publish(kind, map[string]any{
		"hostId": hostID, "kind": kind, "detail": detail, "time": time.Now().Format(time.RFC3339),
	})
}
