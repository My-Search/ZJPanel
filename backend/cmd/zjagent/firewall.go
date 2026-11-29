// 主机防火墙托管：声明式应用 `inet zjpanel`、deadman 确认/回滚、开机自恢复与 panic。
//
// 安全模型：
//   - 面板是规则事实源，Agent 每次应用完整规则集（先 nft -c 校验，再单事务替换）；
//   - 托管模式下新规则先进 pending，超时未确认自动回滚到上一份现场；
//   - 本机状态落盘，Agent/systemd 重启后先回滚未确认变更，再恢复已确认规则；
//   - 只操作独立表，接管 ufw/firewalld 需显式动作并备份原状态。
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	fwmodel "zjpanel/backend/internal/firewall"
)

const (
	fwStatePath = stateDir + "/firewall.json"
	fwPrevPath  = stateDir + "/firewall.prev.nft"
)

// fwManagedState 是 Agent 侧的防火墙状态（与面板 DB 分离：面板存期望，Agent 存实际）。
type fwManagedState struct {
	Revision          int64           `json:"revision"`
	Status            string          `json:"status"` // none|pending|confirmed|rolled_back|failed|disabled
	Policy            fwmodel.Policy  `json:"policy"`
	Rules             []fwmodel.Rule  `json:"rules"`
	Script            string          `json:"script"`
	Hash              string          `json:"hash"`
	TableHash         string          `json:"tableHash"`
	PanelPort         int             `json:"panelPort"`
	AppliedAt         time.Time       `json:"appliedAt"`
	ConfirmDeadline   *time.Time      `json:"confirmDeadline,omitempty"`
	ConfirmedRevision int64           `json:"confirmedRevision"`
	ConfirmedPolicy   *fwmodel.Policy `json:"confirmedPolicy,omitempty"`
	ConfirmedRules    []fwmodel.Rule  `json:"confirmedRules,omitempty"`
	ConfirmedAt       *time.Time      `json:"confirmedAt,omitempty"`
	LastError         string          `json:"lastError,omitempty"`
	Panic             bool            `json:"panic,omitempty"`
	TakenOver         []string        `json:"takenOver,omitempty"`
	UpdatedAt         time.Time       `json:"updatedAt"`
}

var (
	fwMu    sync.Mutex
	fwTimer *time.Timer
)

func loadFWState() *fwManagedState {
	b, err := os.ReadFile(fwStatePath)
	if err != nil {
		return nil
	}
	var st fwManagedState
	if json.Unmarshal(b, &st) != nil {
		return nil
	}
	return &st
}

func saveFWState(st *fwManagedState) {
	st.UpdatedAt = time.Now()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(stateDir, 0o755)
	tmp := fwStatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, fwStatePath)
	}
}

func stopFWTimer() {
	if fwTimer != nil {
		fwTimer.Stop()
		fwTimer = nil
	}
}

// ---- 面板指令入口 ----

func firewallApplyCmd(p map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()

	var req struct {
		Revision      int64          `json:"revision"`
		Policy        fwmodel.Policy `json:"policy"`
		Rules         []fwmodel.Rule `json:"rules"`
		PanelPort     int            `json:"panelPort"`
		AllowConflict bool           `json:"allowConflict"`
	}
	raw, _ := json.Marshal(p)
	if err := json.Unmarshal(raw, &req); err != nil {
		return false, "参数格式错误: " + err.Error()
	}
	pol := fwmodel.NormalizePolicy(req.Policy)
	if err := fwmodel.ValidatePolicy(pol); err != nil {
		return false, err.Error()
	}
	if pol.Mode == fwmodel.ModeManaged {
		if conflict, detail := systemConflict(); conflict && !req.AllowConflict {
			return false, "系统防火墙仍生效（" + detail + "），面板放行可能不生效；请先接管系统防火墙，或勾选「知晓风险继续」"
		}
	}

	st := loadFWState()
	if st != nil && st.Status == "pending" {
		left := 0
		if st.ConfirmDeadline != nil {
			left = int(time.Until(*st.ConfirmDeadline).Seconds())
		}
		return false, fmt.Sprintf("存在未确认的防火墙变更（版本 %d，剩余约 %d 秒），请先确认或回滚", st.Revision, left)
	}

	bans := currentBans()
	script, hash, err := fwmodel.Generate(pol, req.Rules, fwmodel.Options{
		PanelPort: req.PanelPort, SSHPorts: detectSSHPorts(), Bans: bans,
	})
	if err != nil {
		return false, err.Error()
	}

	// 保留变更前现场：回滚、deadman 与重启恢复都依赖它。
	prev, _ := nftRun("list", "table", "inet", zjTable)
	if strings.TrimSpace(prev) != "" {
		_ = os.MkdirAll(stateDir, 0o755)
		_ = os.WriteFile(fwPrevPath, []byte(prev), 0o600)
	} else {
		_ = os.Remove(fwPrevPath)
	}
	if err := applyFirewallScript(script); err != nil {
		return false, err.Error()
	}

	now := time.Now()
	deadline := now.Add(time.Duration(pol.DeadmanSeconds) * time.Second)
	ns := &fwManagedState{
		Revision: req.Revision, Status: "pending", Policy: pol, Rules: req.Rules,
		Script: script, Hash: hash, PanelPort: req.PanelPort, AppliedAt: now,
		ConfirmDeadline: &deadline,
	}
	if st != nil {
		ns.ConfirmedRevision = st.ConfirmedRevision
		ns.ConfirmedPolicy = st.ConfirmedPolicy
		ns.ConfirmedRules = st.ConfirmedRules
		ns.ConfirmedAt = st.ConfirmedAt
		ns.TakenOver = st.TakenOver
	}
	ns.TableHash = currentTableHash()
	saveFWState(ns)
	startDeadman(ns.Revision, pol.DeadmanSeconds)
	return true, firewallStatusJSON()
}

func firewallConfirmCmd(p map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()

	rev := int64(intOf(p["revision"], 0))
	st := loadFWState()
	if st == nil {
		return false, "没有可确认的防火墙变更"
	}
	if st.Status != "pending" {
		if st.Status == "confirmed" && (rev == 0 || st.Revision == rev) {
			return true, firewallStatusJSON()
		}
		return false, "当前没有待确认的防火墙变更"
	}
	if rev != 0 && st.Revision != rev {
		return false, fmt.Sprintf("变更版本不匹配（当前待确认 %d，请求 %d）", st.Revision, rev)
	}
	stopFWTimer()
	now := time.Now()
	pol := st.Policy
	rules := append([]fwmodel.Rule(nil), st.Rules...)
	st.Status = "confirmed"
	st.ConfirmedRevision = st.Revision
	st.ConfirmedPolicy = &pol
	st.ConfirmedRules = rules
	st.ConfirmedAt = &now
	st.ConfirmDeadline = nil
	st.LastError = ""
	saveFWState(st)
	return true, firewallStatusJSON()
}

func firewallRollbackCmd(_ map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()

	st := loadFWState()
	if st == nil {
		return false, "没有可回滚的防火墙变更"
	}
	stopFWTimer()
	if err := restorePrevTable(); err != nil {
		st.Status = "failed"
		st.LastError = err.Error()
		saveFWState(st)
		return false, "回滚失败: " + err.Error()
	}
	st.Status = "rolled_back"
	st.ConfirmDeadline = nil
	st.LastError = ""
	applyConfirmedState(st)
	st.Script = ""
	st.Hash = ""
	st.TableHash = currentTableHash()
	saveFWState(st)
	return true, firewallStatusJSON()
}

// firewallTakeoverCmd 停用 ufw / firewalld 并备份原状态，为托管模式清场。
func firewallTakeoverCmd(p map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()

	force := fwBool(p["force"])
	st := loadFWState()
	if st == nil {
		st = &fwManagedState{Status: "none"}
	}
	var report []string

	if _, err := exec.LookPath("ufw"); err == nil {
		if out, err := exec.Command("ufw", "status").Output(); err == nil && strings.Contains(string(out), "Status: active") {
			_ = os.MkdirAll(stateDir, 0o755)
			_ = os.WriteFile(filepath.Join(stateDir, "firewall.ufw.bak"), out, 0o600)
			cmdOut, err := exec.Command("ufw", "--force", "disable").CombinedOutput()
			if err != nil {
				return false, "停用 ufw 失败: " + strings.TrimSpace(string(cmdOut))
			}
			report = append(report, "已停用 ufw（原状态备份到 "+filepath.Join(stateDir, "firewall.ufw.bak")+"）")
			st.TakenOver = appendUnique(st.TakenOver, "ufw")
		}
	}
	if out, err := exec.Command("systemctl", "is-active", "firewalld").Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
		snap, _ := exec.Command("firewall-cmd", "--list-all").Output()
		_ = os.MkdirAll(stateDir, 0o755)
		_ = os.WriteFile(filepath.Join(stateDir, "firewall.firewalld.bak"), snap, 0o600)
		if cmdOut, err := exec.Command("systemctl", "stop", "firewalld").CombinedOutput(); err != nil {
			return false, "停止 firewalld 失败: " + strings.TrimSpace(string(cmdOut))
		}
		_ = exec.Command("systemctl", "disable", "firewalld").Run()
		report = append(report, "已停止并禁用 firewalld（原状态备份到 "+filepath.Join(stateDir, "firewall.firewalld.bak")+"）")
		st.TakenOver = appendUnique(st.TakenOver, "firewalld")
	}

	conflict, detail := systemConflict()
	if conflict && !force {
		saveFWState(st)
		prefix := ""
		if len(report) > 0 {
			prefix = strings.Join(report, "\n") + "\n"
		}
		return false, prefix + "仍存在冲突：" + detail + "。请手动清理，或勾选「强制接管」继续（放行规则可能被系统规则覆盖）"
	}
	saveFWState(st)
	if len(report) == 0 {
		report = append(report, "未发现生效中的 ufw/firewalld，无需接管")
	}
	return true, strings.Join(report, "\n")
}

func firewallPanicCmd(_ map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()

	stopFWTimer()
	err := deleteFirewallTable()
	st := loadFWState()
	if st == nil {
		st = &fwManagedState{}
	}
	st.Status = "disabled"
	st.Panic = true
	st.ConfirmDeadline = nil
	st.LastError = ""
	saveFWState(st)
	if err != nil {
		return false, "已标记停用，但清理 nft 表失败: " + err.Error()
	}
	return true, "已清空 inet zjpanel 并停用防火墙托管；面板再次应用规则后恢复"
}

// ---- 状态 ----

func firewallStatusJSON() string {
	fw := detectFirewall()
	conflict, detail := systemConflict()
	st := loadFWState()
	managed := fwmodel.ManagedState{Status: "none"}
	drift := false
	if st != nil {
		managed.Revision = st.Revision
		managed.Status = st.Status
		managed.Hash = st.Hash
		managed.Mode = st.Policy.Mode
		managed.Panic = st.Panic
		managed.LastError = st.LastError
		if !st.AppliedAt.IsZero() {
			managed.AppliedAt = st.AppliedAt.Format(time.RFC3339)
		}
		if st.ConfirmedAt != nil {
			managed.ConfirmedAt = st.ConfirmedAt.Format(time.RFC3339)
		}
		if st.Status == "pending" && st.ConfirmDeadline != nil {
			left := int(time.Until(*st.ConfirmDeadline).Seconds())
			if left < 0 {
				left = 0
			}
			managed.RemainingSeconds = left
			managed.ConfirmDeadline = st.ConfirmDeadline.Format(time.RFC3339)
		}
		if st.Status != "disabled" && st.Status != "none" {
			cur := currentTableHash()
			if cur == "" || (st.TableHash != "" && cur != st.TableHash) {
				drift = true
			}
		}
	}
	b, _ := json.Marshal(map[string]any{
		"backend": fw.Backend, "active": fw.Active, "rules": fw.Rules,
		"bans": listBans(), "checkedAt": time.Now(),
		"conflict": conflict, "conflictDetail": detail,
		"managed": managed, "drift": drift,
		"systemRules": systemRulesSummary(),
	})
	return string(b)
}

// ---- deadman / 恢复 ----

// applyConfirmedState 回滚后把内存/落盘状态恢复为「最后已确认」；
// 若从未确认过，则回到无托管规则的叠加基线，避免状态里残留已撤销的 pending 策略。
func applyConfirmedState(st *fwManagedState) {
	if st.ConfirmedPolicy != nil {
		st.Policy = *st.ConfirmedPolicy
		st.Rules = append([]fwmodel.Rule(nil), st.ConfirmedRules...)
		return
	}
	st.Policy = fwmodel.Policy{Mode: fwmodel.ModeOverlay, DefaultInput: fwmodel.ActionAccept}
	st.Rules = nil
}

func startDeadman(revision int64, seconds int) {
	stopFWTimer()
	fwTimer = time.AfterFunc(time.Duration(seconds)*time.Second, func() {
		fwMu.Lock()
		defer fwMu.Unlock()
		st := loadFWState()
		if st == nil || st.Status != "pending" || st.Revision != revision {
			return
		}
		if err := restorePrevTable(); err != nil {
			st.Status = "failed"
			st.LastError = "deadman 回滚失败: " + err.Error()
			saveFWState(st)
			logf("防火墙 deadman 回滚失败: %v", err)
			return
		}
		st.Status = "rolled_back"
		st.ConfirmDeadline = nil
		st.LastError = "超过确认时限，已自动回滚"
		applyConfirmedState(st)
		st.TableHash = currentTableHash()
		saveFWState(st)
		logf("防火墙变更 %d 未确认，已自动回滚", revision)
	})
}

// restoreFirewallOnBoot 在连接面板前恢复本机已确认规则；未确认变更先回滚。
func restoreFirewallOnBoot() {
	fwMu.Lock()
	defer fwMu.Unlock()

	st := loadFWState()
	if st == nil || st.Panic {
		return
	}
	if st.Status == "pending" {
		if err := restorePrevTable(); err != nil {
			logf("开机回滚未确认防火墙变更失败: %v", err)
			return
		}
		st.Status = "rolled_back"
		st.ConfirmDeadline = nil
		applyConfirmedState(st)
		saveFWState(st)
		return
	}
	if st.ConfirmedPolicy == nil {
		return
	}
	script, hash, err := fwmodel.Generate(*st.ConfirmedPolicy, st.ConfirmedRules, fwmodel.Options{
		PanelPort: st.PanelPort, SSHPorts: detectSSHPorts(), Bans: currentBans(),
	})
	if err != nil {
		logf("开机恢复防火墙规则失败: %v", err)
		return
	}
	if err := applyFirewallScript(script); err != nil {
		logf("开机应用防火墙规则失败: %v", err)
		return
	}
	now := time.Now()
	st.Policy = *st.ConfirmedPolicy
	st.Rules = append([]fwmodel.Rule(nil), st.ConfirmedRules...)
	st.Script = script
	st.Hash = hash
	st.Status = "confirmed"
	st.AppliedAt = now
	st.ConfirmDeadline = nil
	st.TableHash = currentTableHash()
	saveFWState(st)
	logf("已恢复防火墙规则（版本 %d）", st.Revision)
}

// ---- nftables 执行 ----

func nftAvailable() error {
	if _, err := exec.LookPath("nft"); err != nil {
		return fmt.Errorf("未安装 nftables：请先安装（Debian/Ubuntu: apt install -y nftables）")
	}
	return nil
}

func applyFirewallScript(script string) error {
	if err := nftAvailable(); err != nil {
		return err
	}
	body := script
	if _, err := nftRun("list", "table", "inet", zjTable); err == nil {
		body = "delete table inet zjpanel\n" + script
	}
	f, err := os.CreateTemp("", "zjpanel-fw-*.nft")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
		return err
	}
	if out, err := exec.Command("nft", "-c", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("规则校验失败: %s", strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("nft", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("规则应用失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func deleteFirewallTable() error {
	out, err := nftRun("delete", "table", "inet", zjTable)
	if err != nil && !strings.Contains(out, "No such file") && !strings.Contains(out, "does not exist") {
		return fmt.Errorf("%s", strings.TrimSpace(out))
	}
	return nil
}

// restorePrevTable 恢复 apply 前的现场；没有备份则删表（保持可达而不是留下半套规则）。
func restorePrevTable() error {
	b, err := os.ReadFile(fwPrevPath)
	if err != nil || strings.TrimSpace(string(b)) == "" {
		return deleteFirewallTable()
	}
	body := string(b)
	if _, err := nftRun("list", "table", "inet", zjTable); err == nil {
		body = "delete table inet zjpanel\n" + body
	}
	f, err := os.CreateTemp("", "zjpanel-fw-prev-*.nft")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
		return err
	}
	if out, err := exec.Command("nft", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return nil
}

func currentTableHash() string {
	out, err := nftRun("list", "table", "inet", zjTable)
	if err != nil {
		return ""
	}
	return structuralHash(out)
}

// structuralHash 忽略动态封禁元素（元素变化不算配置漂移）。
func structuralHash(dump string) string {
	var b strings.Builder
	for _, line := range strings.Split(dump, "\n") {
		if strings.Contains(line, "elements = {") {
			continue
		}
		b.WriteString(strings.TrimSpace(line))
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// ---- 规则上下文 ----

// detectSSHPorts 从 sshd 配置里取实际端口（支持 sshd_config.d），默认 22。
func detectSSHPorts() []int {
	seen := map[int]bool{}
	files := []string{"/etc/ssh/sshd_config"}
	if extra, err := filepath.Glob("/etc/ssh/sshd_config.d/*.conf"); err == nil {
		files = append(files, extra...)
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			t := strings.TrimSpace(line)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			f := strings.Fields(t)
			if len(f) >= 2 && strings.EqualFold(f[0], "Port") {
				if n, err := strconv.Atoi(f[1]); err == nil && n > 0 && n <= 65535 {
					seen[n] = true
				}
			}
		}
	}
	// 22 永远保留放行：即使 sshd 改到非标端口、或配置解析不完整，也避免把 SSH 关在门外；
	// 若 22 没有监听，开放它也不会产生实际暴露。
	seen[22] = true
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

// currentBans 读取当前封禁集合（含剩余 TTL），重新生成规则集时原样带回。
func currentBans() []fwmodel.Ban {
	out, err := nftRun("list", "set", "inet", zjTable, "banned")
	if err != nil {
		return nil
	}
	re := regexp.MustCompile(`([0-9]{1,3}(?:\.[0-9]{1,3}){3})(?:\s+expires\s+([0-9a-z]+))?`)
	seen := map[string]bool{}
	bans := []fwmodel.Ban{}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "elements") {
			continue
		}
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			ip := m[1]
			if seen[ip] {
				continue
			}
			seen[ip] = true
			ttl := 3600
			if m[2] != "" {
				ttl = parseNftTTL(m[2])
			}
			bans = append(bans, fwmodel.Ban{IP: ip, RemainingSeconds: ttl})
		}
	}
	return bans
}

// parseNftTTL 解析 nft 的复合时长（如 59m58s994ms），返回秒。
func parseNftTTL(s string) int {
	total := 0.0
	for i := 0; i < len(s); {
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i {
			i++
			continue
		}
		n, _ := strconv.Atoi(s[i:j])
		k := j
		for k < len(s) && (s[k] < '0' || s[k] > '9') {
			k++
		}
		switch strings.ToLower(s[j:k]) {
		case "d":
			total += float64(n) * 86400
		case "h":
			total += float64(n) * 3600
		case "m":
			total += float64(n) * 60
		case "s":
			total += float64(n)
		case "ms":
			total += float64(n) / 1000
		case "us", "µs":
			total += float64(n) / 1e6
		case "ns":
			total += float64(n) / 1e9
		}
		i = k
	}
	if total < 1 {
		return 1
	}
	return int(total)
}

// systemConflict 判断是否存在会压过面板 accept 的系统级默认拒绝。
func systemConflict() (bool, string) {
	if out, err := exec.Command("ufw", "status").Output(); err == nil && strings.Contains(string(out), "Status: active") {
		return true, "ufw 正在生效"
	}
	if out, err := exec.Command("systemctl", "is-active", "firewalld").Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
		return true, "firewalld 正在运行"
	}
	if out, err := exec.Command("nft", "list", "ruleset").Output(); err == nil {
		if conflict, detail := nftInputDropConflict(string(out)); conflict {
			return true, detail
		}
	}
	if out, err := exec.Command("iptables", "-S").Output(); err == nil {
		if strings.Contains(string(out), "-P INPUT DROP") {
			return true, "iptables INPUT 默认策略为 DROP"
		}
	}
	return false, ""
}

// nftInputDropConflict 只把 input hook 的 policy drop 视为冲突：
// forward 默认拒绝不影响面板入站放行，且 Docker 宿主机常把 FORWARD 设为 DROP。
func nftInputDropConflict(ruleset string) (bool, string) {
	table, chain, hook := "", "", ""
	for _, line := range strings.Split(ruleset, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "table ") {
			table = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(t, "table ")), " {")
			chain, hook = "", ""
			continue
		}
		if strings.HasPrefix(t, "chain ") {
			chain = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(t, "chain ")), " {")
			hook = ""
			continue
		}
		if strings.Contains(t, "hook input") {
			hook = "input"
		} else if strings.Contains(t, "hook ") {
			hook = "other"
		}
		if table != "inet zjpanel" && hook == "input" && strings.Contains(t, "policy drop;") {
			return true, fmt.Sprintf("%s/%s 默认拒绝（nftables）", table, chain)
		}
	}
	return false, ""
}

// systemRulesSummary 系统防火墙只读摘要（供 UI 展示，不参与面板规则计算）。
func systemRulesSummary() []string {
	if out, err := exec.Command("ufw", "status", "numbered").Output(); err == nil && strings.Contains(string(out), "Status: active") {
		return limitedLines(string(out), 40)
	}
	if out, err := exec.Command("firewall-cmd", "--list-all").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return limitedLines(string(out), 40)
	}
	if out, err := exec.Command("nft", "list", "ruleset").Output(); err == nil {
		return nftRulesSummary(string(out), 60)
	}
	if out, err := exec.Command("iptables", "-S").Output(); err == nil {
		return limitedLines(string(out), 60)
	}
	return nil
}

func limitedLines(s string, max int) []string {
	out := []string{}
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimRight(line, " \t")
		if strings.TrimSpace(t) == "" {
			continue
		}
		out = append(out, t)
		if len(out) >= max {
			out = append(out, "…（已截断）")
			break
		}
	}
	return out
}

func nftRulesSummary(s string, max int) []string {
	out := []string{}
	inZJ := false
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || t == "}" {
			continue
		}
		if strings.HasPrefix(t, "table ") {
			inZJ = strings.Contains(t, "inet zjpanel")
			if inZJ {
				continue
			}
		}
		if inZJ {
			continue
		}
		out = append(out, line)
		if len(out) >= max {
			out = append(out, "…（已截断）")
			break
		}
	}
	return out
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func fwBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return false
}

// firewallCLI 本机应急入口：zjagent firewall status|panic。
func firewallCLI() {
	if len(os.Args) < 3 {
		fmt.Println("用法: zjagent firewall <status|panic>")
		return
	}
	switch os.Args[2] {
	case "status":
		fmt.Println(firewallStatusJSON())
	case "panic":
		ok, msg := firewallPanicCmd(nil)
		fmt.Println(msg)
		if !ok {
			os.Exit(1)
		}
	default:
		fmt.Println("未知子命令: " + os.Args[2])
		os.Exit(1)
	}
}
