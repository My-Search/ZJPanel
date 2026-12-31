// Package runner 主机防火墙的声明式执行器与「死人开关」状态机。
//
// 面板与 zjagent 共用同一套实现：
//   - 面板「本机」模式直接在容器内执行 nft（需 NET_ADMIN + nftables）；
//   - 远程主机由 zjagent 执行。
//
// 状态模型：Enabled=true 时下发默认拒绝的完整规则集；新规则先进入 pending_confirm，
// 超时未确认自动回滚到上一份已确认规则；本机状态落盘，进程重启后先回滚未确认变更，
// 再恢复已确认规则。只操作独立表 inet zjpanel，不触碰 Docker 的 ip nat 表。
package runner

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/firewall"
)

// Snapshot 一次已生成/已应用的完整规则快照。
type Snapshot struct {
	SSHPorts     []int             `json:"sshPorts,omitempty"`
	Settings     firewall.Settings `json:"settings"`
	Enabled      bool              `json:"enabled"`
	Rules        []firewall.Rule   `json:"rules"`
	PanelPort    int               `json:"panelPort"`
	LocalMode    bool              `json:"localMode"`
	WanInterface string            `json:"wanInterface,omitempty"`
	WanVPC       bool              `json:"wanVpc,omitempty"`
	Script       string            `json:"script"`
	Hash         string            `json:"hash"`
	PreviousHash string            `json:"previousHash,omitempty"` // 同一已确认版本升级前的脚本哈希
	// ProtectedTCPPorts 是应用时真正写进 allow_tcp 的自动保护端口。
	// 状态页必须展示这份快照，而不是运行时重新探测 SSH 得到的集合，
	// 否则界面显示的放行集合可能与内核不一致。
	ProtectedTCPPorts []int `json:"protectedTcpPorts,omitempty"`
	// KernelHash 是脚本落下后实际 `nft list table` 归一化哈希。
	// 漂移检测以它为基线：nft 会重排集合、把相邻 CIDR 合并成区间、省略 /32，
	// 直接拿生成脚本比对会产生误报。
	KernelHash string `json:"kernelHash,omitempty"`
}

// State Agent / 本机执行器的持久化状态。
type State struct {
	Revision          int64      `json:"revision"`
	AppliedRevision   int64      `json:"appliedRevision"`
	Status            string     `json:"status"`
	ConfirmTimeoutSec int        `json:"confirmTimeoutSec"`
	Active            *Snapshot  `json:"active,omitempty"`
	Pending           *Snapshot  `json:"pending,omitempty"`
	AppliedAt         time.Time  `json:"appliedAt,omitempty"`
	ConfirmedAt       *time.Time `json:"confirmedAt,omitempty"`
	ConfirmDeadline   *time.Time `json:"confirmDeadline,omitempty"`
	LastError         string     `json:"lastError,omitempty"`
	Panic             bool       `json:"panic,omitempty"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

// Request 一次 apply 请求（面板 -> 执行器）。
type Request struct {
	Settings          firewall.Settings `json:"settings"`
	Revision          int64             `json:"revision"`
	Enabled           bool              `json:"enabled"`
	Rules             []firewall.Rule   `json:"rules"`
	ConfirmTimeoutSec int               `json:"confirmTimeoutSec"`
	PanelPort         int               `json:"panelPort"`
	LocalMode         bool              `json:"localMode"`
	Force             bool              `json:"force"`
	AllowConflict     bool              `json:"allowConflict"`
}

// StatusOpts 状态查询时的上下文（无历史快照时的兜底）。
type StatusOpts struct {
	PanelPort int
	LocalMode bool
}

// Runner 执行器实例。一个进程一个实例。
type Runner struct {
	StatePath string
	LegacyLog func(format string, args ...any)
	// 自动回滚重建了整张表；释放 mu 后再向端口转发模块请求刷新，避免锁序反转。
	AfterRollback func() error

	mu    sync.Mutex
	timer *time.Timer
}

// Available 当前进程能否执行 nft（面板本机模式预检用）。
func Available() error { return nftAvailable() }

// New 创建执行器。
func New(statePath string) *Runner {
	return &Runner{StatePath: statePath}
}

// unsupportedDnatErr 旧内核拒绝 ct original proto-dst 时的统一提示。
func unsupportedDnatErr() error {
	return fmt.Errorf("当前内核不支持 ct original proto-dst（需 Linux 4.18+）：无法按 DNAT 前的端口过滤容器映射，已拒绝启用公网默认拒绝；请升级内核，或关闭前置云防火墙")
}

func (r *Runner) logf(format string, args ...any) {
	if r.LegacyLog != nil {
		r.LegacyLog(format, args...)
	}
}

// Apply 生成并原子应用新规则，进入 pending_confirm 等待确认。
func (r *Runner) Apply(req Request) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := nftAvailable(); err != nil {
		return nil, err
	}
	settings, err := req.Settings.Normalize()
	if err != nil {
		return nil, err
	}
	pol := firewall.NormalizePolicy(firewall.Policy{Enabled: req.Enabled, ConfirmTimeoutSec: req.ConfirmTimeoutSec, Settings: settings})
	if err := firewall.ValidatePolicy(pol); err != nil {
		return nil, err
	}
	st := r.loadLocked()
	if st != nil && st.Status == firewall.StatusPending && !req.Force {
		left := 0
		if st.ConfirmDeadline != nil {
			left = int(time.Until(*st.ConfirmDeadline).Seconds())
		}
		return nil, fmt.Errorf("存在未确认的防火墙变更（版本 %d，剩余约 %d 秒），请先确认或回滚", st.Revision, left)
	}
	if pol.Enabled {
		if conflict, detail := systemConflict(); conflict && !req.AllowConflict {
			return nil, fmt.Errorf("系统防火墙仍生效（%s），面板放行可能被系统规则覆盖；请先接管系统防火墙，或勾选「知晓风险继续」", detail)
		}
	}
	rules, err := normalizeRules(req.Rules)
	if err != nil {
		return nil, err
	}

	route := firewall.DetectRoute()
	wan := ""
	if route.Filter {
		wan = route.Interface
	}
	opt := firewall.Options{
		PanelPort: req.PanelPort, IncludePanelPort: req.LocalMode,
		SSHPorts: firewall.DetectSSHPorts(), WanInterface: wan,
	}
	res, err := firewall.Generate(pol, rules, opt)
	if err != nil {
		return nil, err
	}
	if err := validateScript(res.Script); err != nil {
		if pol.Enabled && isCompatDnatError(err) {
			return nil, unsupportedDnatErr()
		}
		return nil, err
	}

	if err := applyPreservingBans(res.Script, r.logf); err != nil {
		// 语法校验通过但内核拒收（旧内核的另一种表现）：同样按 fail-closed 处理。
		if pol.Enabled && isCompatDnatError(err) {
			return nil, unsupportedDnatErr()
		}
		return nil, err
	}

	now := time.Now()
	deadline := now.Add(time.Duration(pol.ConfirmTimeoutSec) * time.Second)
	snap := &Snapshot{
		Enabled: pol.Enabled, Rules: rules, PanelPort: req.PanelPort, LocalMode: req.LocalMode,
		WanInterface: wan, WanVPC: route.VPC,
		Script: res.Script, Hash: res.Hash, KernelHash: structuralHash(tableDump()),
		ProtectedTCPPorts: res.ProtectedTCPPorts, SSHPorts: opt.SSHPorts, Settings: settings,
	}
	if st == nil {
		st = &State{Status: firewall.StatusDisabled}
	}
	st.Revision = req.Revision
	st.Status = firewall.StatusPending
	st.ConfirmTimeoutSec = pol.ConfirmTimeoutSec
	st.Pending = snap
	st.AppliedAt = now
	st.ConfirmDeadline = &deadline
	st.LastError = ""
	st.Panic = false
	if err := r.saveLocked(st); err != nil {
		if rollbackErr := r.restoreActiveLocked(st); rollbackErr != nil {
			return nil, fmt.Errorf("保存待确认规则失败: %w；恢复旧规则失败: %v", err, rollbackErr)
		}
		return nil, fmt.Errorf("保存待确认规则失败，已恢复旧规则: %w", err)
	}
	r.startDeadmanLocked(st.Revision, pol.ConfirmTimeoutSec)
	return r.statusLocked(st, StatusOpts{PanelPort: req.PanelPort, LocalMode: req.LocalMode}), nil
}

// Confirm 保留不传哈希的旧调用入口；本机和远程面板均传入下发时记录的哈希。
func (r *Runner) Confirm(revision int64) (map[string]any, error) {
	return r.ConfirmHash(revision, "")
}

// ConfirmHash 在持锁期间复核待确认快照与内核基线，确认成功落盘后才撤销回滚。
func (r *Runner) ConfirmHash(revision int64, hash string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	st := r.loadLocked()
	if st == nil || (revision != 0 && st.Revision != revision) {
		return nil, fmt.Errorf("没有匹配版本的防火墙变更")
	}
	pending := st.Status == firewall.StatusPending
	snap := st.Pending
	if !pending {
		// 只有已确认的同一版本可以重试，回滚后 revision 仍是最后下发的版本。
		if st.AppliedRevision != st.Revision || st.Panic || (st.Status != firewall.StatusActive && st.Status != firewall.StatusDisabled) {
			return nil, fmt.Errorf("当前没有待确认的防火墙变更")
		}
		snap = st.Active
	}
	if snap == nil || snap.Hash == "" || (hash != "" && hash != snap.Hash) ||
		(snap.Enabled && !firewall.ProtocolScoped(snap.Script)) || !snap.matchesKernel(tableDump()) {
		return nil, fmt.Errorf("防火墙规则或内核状态与下发版本不一致")
	}
	if pending {
		now := time.Now()
		if st.ConfirmDeadline == nil || !now.Before(*st.ConfirmDeadline) {
			return nil, fmt.Errorf("防火墙确认已超时")
		}
		st.Active, st.Pending = snap, nil
		st.Status = firewall.StatusActive
		if !snap.Enabled {
			st.Status = firewall.StatusDisabled
		}
		st.AppliedRevision = st.Revision
		st.ConfirmedAt = &now
		st.ConfirmDeadline = nil
		st.LastError = ""
		if err := r.saveLocked(st); err != nil {
			return nil, err
		}
		r.stopTimerLocked()
	}
	return r.statusLocked(st, StatusOpts{}), nil
}

func (s *Snapshot) matchesKernel(dump string) bool {
	if dump == "" || s.Script == "" {
		return false
	}
	baseline := s.KernelHash
	if baseline == "" { // 旧状态没有内核 dump 基线
		baseline = structuralHash(s.Script)
	}
	return structuralHash(dump) == baseline
}

// Rollback 立即回滚到上一份已确认规则；从未确认过则仅保留动态封禁。
func (r *Runner) Rollback() (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	st := r.loadLocked()
	if st == nil || st.Status != firewall.StatusPending {
		return nil, fmt.Errorf("当前没有待回滚的防火墙变更")
	}
	r.stopTimerLocked()
	if err := r.restoreActiveLocked(st); err != nil {
		st.Status = firewall.StatusFailed
		st.LastError = "回滚失败: " + err.Error()
		st.ConfirmDeadline = nil
		r.saveLocked(st)
		return nil, fmt.Errorf("回滚失败: %s", err.Error())
	}
	st.Status = firewall.StatusRolledBack
	st.Pending = nil
	st.ConfirmDeadline = nil
	st.LastError = "已手动回滚"
	if err := r.saveLocked(st); err != nil {
		return nil, err
	}
	return r.statusLocked(st, StatusOpts{}), nil
}

// Panic 应急停用：清空独立表，保留动态封禁能力所需的最小表结构。
func (r *Runner) Panic() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.stopTimerLocked()
	if err := deleteTable(); err != nil {
		return "", fmt.Errorf("清空 nft 表失败: %s", err.Error())
	}
	st := r.loadLocked()
	if st == nil {
		st = &State{}
	}
	st.Status = firewall.StatusDisabled
	st.Pending = nil
	st.Active = nil
	st.ConfirmDeadline = nil
	st.LastError = ""
	st.Panic = true
	r.saveLocked(st)
	// 重建只含 ban 集合的空表，让 WAF/SSH 防御的动态封禁继续有效。
	if err := applyScript(disabledOnlyScript()); err != nil {
		return "已清空 inet zjpanel 并停用防火墙托管，但重建封禁表失败: " + err.Error(), nil
	}
	return "已清空 inet zjpanel 并停用防火墙托管；面板再次应用规则后恢复", nil
}

// RestoreOnBoot 进程启动时恢复：未确认变更先回滚，已确认规则重新落盘。
func (r *Runner) RestoreOnBoot() {
	r.mu.Lock()
	defer r.mu.Unlock()

	st := r.loadLocked()
	if st == nil {
		if !tableExists() {
			if err := applyScript(disabledOnlyScript()); err == nil {
				r.logf("已初始化 inet zjpanel（仅动态封禁）")
			}
		}
		return
	}
	if st.Panic {
		return
	}
	if st.Status == firewall.StatusPending {
		if err := r.restoreActiveLocked(st); err != nil {
			r.logf("开机回滚未确认防火墙变更失败: %v", err)
			return
		}
		st.Status = firewall.StatusRolledBack
		st.Pending = nil
		st.ConfirmDeadline = nil
		st.LastError = "进程重启时存在未确认变更，已回滚"
		r.saveLocked(st)
		r.logf("已回滚未确认的防火墙变更")
		return
	}
	if st.Active != nil && st.Active.Script != "" {
		if err := r.restoreActiveLocked(st); err != nil {
			r.logf("开机恢复防火墙规则失败: %v", err)
			return
		}
		if st.Revision != st.AppliedRevision {
			st.Status = firewall.StatusRolledBack
		} else if st.Active.Enabled {
			st.Status = firewall.StatusActive
		} else {
			st.Status = firewall.StatusDisabled
		}
		st.Pending = nil
		st.AppliedAt = time.Now()
		r.saveLocked(st)
		r.logf("已恢复防火墙规则（版本 %d）", st.Revision)
		return
	}
	if !tableExists() {
		_ = applyScript(disabledOnlyScript())
	}
}

func (r *Runner) restoreActiveLocked(st *State) error {
	if st.Active != nil && strings.TrimSpace(st.Active.Script) != "" {
		// 迁移在内存副本中完成，内核提交成功后才替换已确认快照。
		snap := *st.Active
		if snap.Enabled {
			script, hash := firewall.UpgradeProtocolMatches(snap.Script)
			if script != snap.Script {
				snap.PreviousHash, snap.Script, snap.Hash = snap.Hash, script, hash
			}
		}
		if err := applyPreservingBans(snap.Script, r.logf); err != nil {
			return err
		}
		snap.KernelHash = structuralHash(tableDump())
		st.Active = &snap
		return nil
	}
	// 从未确认过任何版本：回到「仅动态封禁」的最小表，而不是删表——
	// 否则 WAF/SSH 防御的封禁集合会一起丢失，回滚期间攻击者立即被放行。
	return applyPreservingBans(disabledOnlyScript(), r.logf)
}

func (r *Runner) startDeadmanLocked(revision int64, seconds int) {
	r.stopTimerLocked()
	if seconds <= 0 {
		seconds = firewall.DefaultConfirmTimeout
	}
	r.timer = time.AfterFunc(time.Duration(seconds)*time.Second, func() {
		if r.rollbackExpired(revision) && r.AfterRollback != nil {
			if err := r.AfterRollback(); err != nil {
				r.logf("自动回滚后刷新端口转发放行失败: %v", err)
			}
		}
	})
}

func (r *Runner) rollbackExpired(revision int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.loadLocked()
	if st == nil || st.Status != firewall.StatusPending || st.Revision != revision {
		return false
	}
	if err := r.restoreActiveLocked(st); err != nil {
		st.Status = firewall.StatusFailed
		st.LastError = "deadman 自动回滚失败: " + err.Error()
		st.ConfirmDeadline = nil
		r.saveLocked(st)
		r.logf("防火墙 deadman 回滚失败: %v", err)
		return false
	}
	st.Status = firewall.StatusRolledBack
	st.Pending = nil
	st.ConfirmDeadline = nil
	st.LastError = "超过确认时限，已自动回滚"
	r.saveLocked(st)
	r.logf("防火墙变更 %d 未确认，已自动回滚", revision)
	return true
}

func (r *Runner) stopTimerLocked() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

// ---- 动态封禁 ----

// EnsureBanTable 确保独立表与 ban_v4/ban_v6 集合存在。
func (r *Runner) EnsureBanTable() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureBanTableLocked()
}

func (r *Runner) ensureBanTableLocked() error {
	if !tableExists() {
		// 表被外部删除（手工 nft flush / 其他工具）时，按本地状态恢复，
		// 不能无条件落一张放行表，否则已启用的前置防火墙会被静默打开。
		st := r.loadLocked()
		if st != nil && !st.Panic {
			if st.Pending != nil && strings.TrimSpace(st.Pending.Script) != "" {
				return applyScript(st.Pending.Script)
			}
			if st.Active != nil && strings.TrimSpace(st.Active.Script) != "" {
				return applyScript(st.Active.Script)
			}
		}
		return applyScript(disabledOnlyScript())
	}
	for _, set := range []string{"ban_v4", "ban_v6"} {
		if _, err := nftRun("list", "set", "inet", tableName, set); err != nil {
			st := r.loadLocked()
			if st != nil {
				if st.Pending != nil && st.Pending.Script != "" {
					return applyPreservingBans(st.Pending.Script, r.logf)
				}
				if st.Active != nil && st.Active.Script != "" {
					return applyPreservingBans(st.Active.Script, r.logf)
				}
			}
			// 升级窗口：旧版表只有 banned 集合，且新执行器还没有状态文件。
			// 此时不能重建为 disabled-only（会把旧版 managed 规则一起放开），
			// 保持旧表不动，封禁由 AddBan 的 banned 兜底分支继续写入。
			if _, oldErr := nftRun("list", "set", "inet", tableName, "banned"); oldErr == nil {
				return nil
			}
			// 表结构异常且无旧 banned：按当前期望规则重建，重建前导出旧封禁。
			return applyPreservingBans(disabledOnlyScript(), r.logf)
		}
	}
	return nil
}

// AddBan 增加一条带 TTL 的封禁（IPv4/IPv6 自动落对应集合）。
func (r *Runner) AddBan(ip string, seconds int) (string, error) {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return "", fmt.Errorf("仅支持合法 IP 地址")
	}
	if seconds < 60 {
		seconds = 60
	}
	if seconds > 7*24*3600 {
		seconds = 7 * 24 * 3600
	}
	normalized := parsed.String()
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.ensureBanTableLocked(); err != nil {
		return "", err
	}
	set := "ban_v4"
	if parsed.To4() == nil {
		set = "ban_v6"
	}
	out, err := nftRun("add", "element", "inet", tableName, set, "{", normalized, "timeout", fmt.Sprintf("%ds", seconds), "}")
	if err != nil {
		if strings.Contains(out, "already exists") || strings.Contains(out, "File exists") {
			return fmt.Sprintf("%s 已在封禁列表中", normalized), nil
		}
		// 升级窗口兜底：旧版只有 banned 集合。
		if set == "ban_v4" {
			if out2, err2 := nftRun("add", "element", "inet", tableName, "banned", "{", normalized, "timeout", fmt.Sprintf("%ds", seconds), "}"); err2 == nil {
				return fmt.Sprintf("已封禁 %s，%d 秒后自动解封", normalized, seconds), nil
			} else if strings.Contains(out2, "already exists") || strings.Contains(out2, "File exists") {
				return fmt.Sprintf("%s 已在封禁列表中", normalized), nil
			}
		}
		return "", fmt.Errorf("封禁失败: %s", out)
	}
	return fmt.Sprintf("已封禁 %s，%d 秒后自动解封", normalized, seconds), nil
}

// RemoveBan 解封一个 IP。
func (r *Runner) RemoveBan(ip string) (string, error) {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return "", fmt.Errorf("仅支持合法 IP 地址")
	}
	normalized := parsed.String()
	set := "ban_v4"
	if parsed.To4() == nil {
		set = "ban_v6"
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	out, err := nftRun("delete", "element", "inet", tableName, set, "{", normalized, "}")
	if err != nil {
		if !nftElementMissing(out) {
			return "", fmt.Errorf("解封失败: %s", out)
		}
		// 旧版 banned 集合兜底
		if _, err2 := nftRun("delete", "element", "inet", tableName, "banned", "{", normalized, "}"); err2 == nil {
			return "已解封 " + normalized, nil
		}
		return "已解封 " + normalized + "（不在封禁列表中）", nil
	}
	return "已解封 " + normalized, nil
}

// ---- 状态 ----

// Status 返回与旧版字段兼容的完整状态。
func (r *Runner) Status(opts StatusOpts) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusLocked(r.loadLocked(), opts)
}

func (r *Runner) statusLocked(st *State, opts StatusOpts) map[string]any {
	fw := detectFirewall()
	conflict, detail := systemConflict()
	dump := tableDump()

	managed := firewall.ManagedState{Status: firewall.StatusNone}
	drift := false
	panelPort, localMode := opts.PanelPort, opts.LocalMode
	var expected *Snapshot
	if st != nil {
		managed.Revision = st.Revision
		managed.AppliedRevision = st.AppliedRevision
		managed.Status = st.Status
		managed.LastError = st.LastError
		managed.Panic = st.Panic
		if st.Pending != nil {
			expected = st.Pending
		} else if st.Active != nil {
			expected = st.Active
		}
		if expected != nil {
			managed.Enabled = expected.Enabled
			managed.Hash = expected.Hash
			managed.PreviousHash = expected.PreviousHash
			managed.ProtocolScoped = expected.Enabled && firewall.ProtocolScoped(expected.Script)
			managed.ProtectedKnown = len(expected.ProtectedTCPPorts) > 0 || len(expected.SSHPorts) > 0
			panelPort, localMode = expected.PanelPort, expected.LocalMode
		}
		if !st.AppliedAt.IsZero() {
			managed.AppliedAt = st.AppliedAt.Format(time.RFC3339)
		}
		if st.ConfirmedAt != nil {
			managed.ConfirmedAt = st.ConfirmedAt.Format(time.RFC3339)
		}
		if st.Status == firewall.StatusPending && st.ConfirmDeadline != nil {
			left := int(time.Until(*st.ConfirmDeadline).Seconds())
			if left < 0 {
				left = 0
			}
			managed.RemainingSeconds = left
			managed.ConfirmDeadline = st.ConfirmDeadline.Format(time.RFC3339)
		}
		if expected != nil {
			drift = !expected.matchesKernel(dump)
		}
	}

	ssh := firewall.DetectSSHPorts()
	protected := firewall.ProtectedTCPPorts(panelPort, localMode, ssh)
	if expected != nil && managed.ProtectedKnown {
		// 快照是内核里真实生效的那一份；运行时探测只用于没有快照的旧状态。
		protected = append([]int(nil), expected.ProtectedTCPPorts...)
	}
	managed.ProtectedTCP = protected

	probe := firewall.DetectRoute()
	anti := firewall.AntiSpoofInfo{Enabled: probe.Filter, Interface: probe.Interface, Mode: "filter"}
	if probe.VPC {
		anti.Mode = "vpc"
	}
	if probe.Interface == "" {
		anti.Mode = "none"
	}
	if st != nil {
		warm := st.Pending
		if warm == nil {
			warm = st.Active
		}
		if warm != nil {
			anti.Interface = warm.WanInterface
			anti.Enabled = warm.WanInterface != ""
			anti.Mode = "filter"
			if warm.WanVPC {
				anti.Mode = "vpc"
			}
			if warm.WanInterface == "" && !warm.WanVPC {
				anti.Mode = "none"
			}
		}
	}

	// managed 统一以 JSON 对象返回：本机 HTTP 直出与远程 Agent RPC 走同一个字段结构，
	// 面板侧 syncFirewallRevision 才能用 map 断言解析。
	var managedMap map[string]any
	if b, err := json.Marshal(managed); err == nil {
		_ = json.Unmarshal(b, &managedMap)
	}
	if managedMap == nil {
		managedMap = map[string]any{"status": firewall.StatusNone}
	}

	return map[string]any{
		"backend": fw.Backend, "active": fw.Active, "rules": countRules(dump),
		"bans": listBanItems(), "checkedAt": time.Now(),
		"conflict": conflict, "conflictDetail": detail,
		"managed": managedMap, "drift": drift,
		"detectedSSH": ssh, "bound": boundPorts(), "forwardChain": readForwardChain(dump),
		"effective":    effectivePolicy(st, expected, drift, dump),
		"systemRules":  systemRulesSummary(),
		"antiSpoof":    anti,
		"nftAvailable": nftAvailable() == nil,
	}
}

// ---- 持久化 ----

func (r *Runner) loadLocked() *State {
	b, err := os.ReadFile(r.StatePath)
	if err != nil {
		return nil
	}
	var st State
	if json.Unmarshal(b, &st) != nil {
		return nil
	}
	return &st
}

func (r *Runner) saveLocked(st *State) (err error) {
	defer func() {
		if err != nil {
			r.logf("防火墙状态保存失败: %v", err)
		}
	}()
	st.UpdatedAt = time.Now()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.StatePath), 0o755); err != nil {
		return err
	}
	tmp := r.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, r.StatePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---- 辅助 ----

func normalizeRules(rules []firewall.Rule) ([]firewall.Rule, error) {
	out := make([]firewall.Rule, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		r = firewall.NormalizeRule(r)
		if err := firewall.ValidateRule(r); err != nil {
			return nil, fmt.Errorf("规则 %d 不合法: %w", r.ID, err)
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func disabledOnlyScript() string {
	res, _ := firewall.Generate(firewall.Policy{Enabled: false}, nil, firewall.Options{})
	return res.Script
}
