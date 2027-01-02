// nftables 执行层：原子替换 inet zjpanel、动态封禁集合读写、系统防火墙检测。
//
// 只操作独立表 inet zjpanel，严禁 flush ruleset（会清空 Docker 维护的 ip nat 表）。
package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"zjpanel/backend/internal/pkg"
)

const tableName = "zjpanel"

type banElem struct {
	Set     string
	IP      string
	Seconds int
}

func nftRun(args ...string) (string, error) {
	out, err := pkg.Command("nft", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func nftAvailable() error {
	if _, err := exec.LookPath("nft"); err != nil {
		return fmt.Errorf("未安装 nftables：请先安装（Debian/Ubuntu: apt install -y nftables；Alpine: apk add nftables）")
	}
	return nil
}

func tableExists() bool {
	_, err := nftRun("list", "table", "inet", tableName)
	return err == nil
}

// nftElementMissing 判断删除集合元素的报错是否只是“元素/集合不存在”，
// 这种情况下解封可以视为已完成；真正的语法或权限错误必须返回给调用方。
func nftElementMissing(out string) bool {
	for _, s := range []string{"interval not found", "No such file or directory", "element not found", "does not exist"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

func deleteTable() error {
	out, err := nftRun("delete", "table", "inet", tableName)
	if err != nil && !strings.Contains(out, "No such file") && !strings.Contains(out, "does not exist") {
		return fmt.Errorf("%s", out)
	}
	return nil
}

// writeTemp 写入临时 nft 脚本文件。
func writeTemp(prefix, content string) (string, error) {
	f, err := os.CreateTemp("", prefix+"-*.nft")
	if err != nil {
		return "", err
	}
	name := f.Name()
	_ = f.Close()
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// validateScript 做 nft -c 干跑校验，不改变内核状态。
func validateScript(script string) error {
	if err := nftAvailable(); err != nil {
		return err
	}
	body := script
	if tableExists() {
		body = "delete table inet " + tableName + "\n" + script
	}
	name, err := writeTemp("zjpanel-fw-check", body)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if out, err := pkg.Command("nft", "-c", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return nil
}

func pfAllowChainPresent() bool {
	_, err := nftRun("list", "chain", "inet", tableName, "pf_allow")
	return err == nil
}

func pfAllowJumpPresent() bool {
	out, err := nftRun("list", "chain", "inet", tableName, "input")
	if err != nil {
		return false
	}
	return strings.Contains(out, "jump pf_allow")
}

func pfAllowPatchScript(hasChain, hasJump bool, script string) string {
	prefix := ""
	if !hasChain {
		prefix += "add chain inet " + tableName + " pf_allow\n"
	}
	if !hasJump {
		prefix += "add rule inet " + tableName + " input jump pf_allow\n"
	}
	return prefix + script
}

// SyncPFAllow 只刷新 pf_allow 子链，不重建整张表。
// 表不存在（防火墙未接管）时直接跳过：此时没有默认拒绝，无需放行。
// 旧版本防火墙升级后可能还没有 pf_allow 链/跳转：这里按最小补丁补齐，
// 不触发整表重建，也不进入 deadman 回滚流程。
func SyncPFAllow(script string) error {
	if !tableExists() {
		return nil
	}
	name, err := writeTemp("zjpanel-pf", pfAllowPatchScript(pfAllowChainPresent(), pfAllowJumpPresent(), script))
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if out, err := pkg.Command("nft", "-c", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("pf_allow 校验失败: %s", strings.TrimSpace(string(out)))
	}
	if out, err := pkg.Command("nft", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("pf_allow 应用失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// SyncPFAllow 是 Runner 上的兼容入口，便于本机模式直接调用。
// 必须与整表 Apply 共用同一把锁，避免 nft 脚本交叉执行。
func (r *Runner) SyncPFAllow(script string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return SyncPFAllow(script)
}

// applyScript 原子替换整张表。
func applyScript(script string) error {
	if err := nftAvailable(); err != nil {
		return err
	}
	body := script
	if tableExists() {
		body = "delete table inet " + tableName + "\n" + script
	}
	name, err := writeTemp("zjpanel-fw", body)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if out, err := pkg.Command("nft", "-c", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("规则校验失败: %s", strings.TrimSpace(string(out)))
	}
	if out, err := pkg.Command("nft", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("规则应用失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// applyPreservingBans 重建表前导出动态封禁，应用后原样回填，封禁状态无损继承。
func applyPreservingBans(script string, logf func(string, ...any)) error {
	bans := readAllBans()
	if err := applyScript(script); err != nil {
		return err
	}
	if err := writeBans(bans); err != nil && logf != nil {
		logf("回填动态封禁失败: %v", err)
	}
	return nil
}

// readAllBans 读取 ban_v4 / ban_v6 两个集合中的封禁项与剩余 TTL；
// 升级窗口内旧版只有 `banned` 集合，也一并读取并归入 ban_v4，避免重建时丢封禁。
func readAllBans() []banElem {
	out := []banElem{}
	seen := map[string]bool{}
	for _, set := range []string{"ban_v4", "ban_v6"} {
		text, err := nftRun("list", "set", "inet", tableName, set)
		if err != nil {
			continue
		}
		for _, e := range parseSetElements(text) {
			if seen[e.IP] {
				continue
			}
			seen[e.IP] = true
			e.Set = set
			out = append(out, e)
		}
	}
	if text, err := nftRun("list", "set", "inet", tableName, "banned"); err == nil {
		for _, e := range parseSetElements(text) {
			if seen[e.IP] {
				continue
			}
			seen[e.IP] = true
			e.Set = "ban_v4"
			out = append(out, e)
		}
	}
	return out
}

// parseSetElements 解析 `nft list set` 输出中的 elements 块。
func parseSetElements(text string) []banElem {
	start := strings.Index(text, "elements")
	if start < 0 {
		return nil
	}
	open := strings.Index(text[start:], "{")
	if open < 0 {
		return nil
	}
	raw := text[start+open+1:]
	close := strings.Index(raw, "}")
	if close < 0 {
		return nil
	}
	section := raw[:close]
	var out []banElem
	for _, item := range strings.Split(section, ",") {
		fields := strings.Fields(strings.TrimSpace(item))
		if len(fields) == 0 {
			continue
		}
		ip := fields[0]
		if net.ParseIP(ip) == nil {
			continue
		}
		secs := 0
		for i := 1; i+1 < len(fields); i++ {
			switch strings.ToLower(fields[i]) {
			case "expires":
				secs = parseTTL(fields[i+1])
			case "timeout":
				// nft dump 会同时打印 timeout 配置值和 expires 剩余值；
				// 以 expires 为准，没有 expires 时才退回 timeout。
				if secs == 0 {
					secs = parseTTL(fields[i+1])
				}
			}
		}
		out = append(out, banElem{IP: ip, Seconds: secs})
	}
	return out
}

// writeBans 批量回填封禁元素（单事务）。
func writeBans(bans []banElem) error {
	if len(bans) == 0 {
		return nil
	}
	var b strings.Builder
	for _, e := range bans {
		ttl := e.Seconds
		if ttl < 1 {
			ttl = 1
		}
		fmt.Fprintf(&b, "add element inet %s %s { %s timeout %ds }\n", tableName, e.Set, e.IP, ttl)
	}
	name, err := writeTemp("zjpanel-fw-bans", b.String())
	if err != nil {
		return err
	}
	defer os.Remove(name)
	out, err := pkg.Command("nft", "-f", name).CombinedOutput()
	if err != nil {
		// 元素已存在不算失败（并发封禁/重复回填）。
		if strings.Contains(string(out), "already exists") || strings.Contains(string(out), "File exists") {
			return nil
		}
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// parseTTL 解析 nft 的复合时长（如 59m58s994ms），返回秒。
func parseTTL(s string) int {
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

func listBanItems() []map[string]any {
	out := []map[string]any{}
	seen := map[string]bool{}
	add := func(set string) {
		text, err := nftRun("list", "set", "inet", tableName, set)
		if err != nil {
			return
		}
		for _, e := range parseSetElements(text) {
			if seen[e.IP] {
				continue
			}
			seen[e.IP] = true
			item := map[string]any{"ip": e.IP}
			if e.Seconds > 0 {
				item["expires"] = fmt.Sprintf("%ds", e.Seconds)
			}
			out = append(out, item)
		}
	}
	for _, set := range []string{"ban_v4", "ban_v6"} {
		add(set)
	}
	// 升级窗口旧版只有 banned 集合。
	add("banned")
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["ip"]) < fmt.Sprint(out[j]["ip"])
	})
	return out
}

func tableDump() string {
	out, err := nftRun("list", "table", "inet", tableName)
	if err != nil {
		return ""
	}
	return out
}

// ipv4Slash32 匹配 IPv4 的 /32 写法：nft 落盘后会把 203.0.113.9/32 打印成
// 203.0.113.9（二者语义相同），漂移比对必须视为等价。
var ipv4Slash32 = regexp.MustCompile(`([0-9]{1,3}(?:\.[0-9]{1,3}){3})/32`)

// 只忽略本模块写入的匿名计数值，匹配条件、序号和其他规则仍参与漂移比较。
var ruleCounter = regexp.MustCompile(`\bcounter packets ([0-9]+) bytes ([0-9]+) comment "zjp:rule:([0-9]+)"$`)

// normalizeForCompare 归一化 nft 脚本文本：去掉注释/空白，整块移除 ban_v4/ban_v6
// 集合定义（运行时封禁状态不参与漂移判断），并把 nft dump 的等价写法折叠成同一形态：
//   - `priority filter - 5` → `priority-5`（filter 基数即 0）
//   - `ipv6-icmp` → `icmpv6`（nft 1.x 的两种叫法）
//   - IPv4 `/32` → 裸 IP（nft dump 的标准写法）
//   - 花括号内的逗号列表排序（集合语义无序，dump 会按内核内部顺序输出）
//
// 端口白名单集合仍参与比较。
func normalizeForCompare(text string) string {
	var b strings.Builder
	skipBanSet := false
	skipPFChain := false
	depth := 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if skipBanSet || skipPFChain {
			depth += strings.Count(trimmed, "{") - strings.Count(trimmed, "}")
			if depth <= 0 {
				skipBanSet = false
				skipPFChain = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "chain pf_allow") {
			skipPFChain = true
			depth = strings.Count(trimmed, "{") - strings.Count(trimmed, "}")
			continue
		}
		if strings.HasPrefix(trimmed, "set ") {
			name := strings.Fields(trimmed)
			if len(name) >= 2 {
				n := strings.TrimSuffix(name[1], "{")
				if n == "ban_v4" || n == "ban_v6" {
					skipBanSet = true
					depth = strings.Count(trimmed, "{") - strings.Count(trimmed, "}")
					continue
				}
			}
		}
		if strings.HasPrefix(trimmed, "#") || trimmed == "" {
			continue
		}
		trimmed = ruleCounter.ReplaceAllString(trimmed, `counter comment "zjp:rule:$3"`)
		s := strings.Join(strings.Fields(trimmed), "")
		s = strings.ReplaceAll(s, "priorityfilter-", "priority-")
		s = strings.ReplaceAll(s, "priorityfilter+", "priority+")
		s = strings.ReplaceAll(s, "ipv6-icmp", "icmpv6")
		s = ipv4Slash32.ReplaceAllString(s, "$1")
		s = canonicalizeBraces(s)
		b.WriteString(s)
		b.WriteByte('\n')
	}
	return b.String()
}

// canonicalizeBraces 对单行中的花括号列表排序（逗号分隔、无嵌套）。
// nft dump 会把 `{ echo-request, time-exceeded }` 按内核顺序重排，文本哈希必须与此无关。
func canonicalizeBraces(s string) string {
	open := strings.Index(s, "{")
	if open < 0 {
		return s
	}
	close := strings.Index(s[open:], "}")
	if close < 0 {
		return s
	}
	inner := s[open+1 : open+close]
	if strings.Contains(inner, "{") {
		return s
	}
	items := strings.Split(inner, ",")
	sort.Strings(items)
	joined := strings.Join(items, ",")
	head := s[:open+1] + joined + "}"
	return head + canonicalizeBraces(s[open+close+1:])
}

func structuralHash(text string) string {
	sum := sha256.Sum256([]byte(normalizeForCompare(text)))
	return hex.EncodeToString(sum[:])
}

// countRules 统计表中的规则条数（不含 chain policy 行与集合定义）。
func countRules(dump string) int {
	count := 0
	for _, line := range strings.Split(dump, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.Contains(t, "type filter hook") || strings.HasSuffix(t, "{") {
			continue
		}
		if strings.Contains(t, " accept") || strings.Contains(t, " drop") || strings.Contains(t, "policy ") {
			count++
		}
	}
	return count
}

type fwInfo struct {
	Backend string `json:"backend"` // nftables | ufw | firewalld | iptables | none
	Active  bool   `json:"active"`
	Rules   int    `json:"rules"`
}

func detectFirewall() fwInfo {
	if out, err := pkg.Command("nft", "list", "ruleset").Output(); err == nil {
		rules := 0
		for _, line := range strings.Split(string(out), "\n") {
			t := strings.TrimSpace(line)
			if strings.Contains(t, " accept") || strings.Contains(t, " drop") {
				rules++
			}
		}
		return fwInfo{Backend: "nftables", Active: rules > 0, Rules: rules}
	}
	if out, err := pkg.Command("ufw", "status").Output(); err == nil {
		active := strings.Contains(string(out), "Status: active")
		r := 0
		if active {
			r = len(strings.Split(strings.TrimSpace(string(out)), "\n")) - 4
			if r < 0 {
				r = 0
			}
		}
		return fwInfo{Backend: "ufw", Active: active, Rules: r}
	}
	if out, err := pkg.Command("firewall-cmd", "--state").Output(); err == nil && strings.Contains(string(out), "running") {
		return fwInfo{Backend: "firewalld", Active: true}
	}
	if out, err := pkg.Command("iptables", "-S").Output(); err == nil {
		rules := 0
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if strings.HasPrefix(l, "-A ") {
				rules++
			}
		}
		return fwInfo{Backend: "iptables", Active: rules > 0, Rules: rules}
	}
	return fwInfo{Backend: "none"}
}

// systemConflict 判断是否存在会压过面板 accept 的系统级默认拒绝。
func systemConflict() (bool, string) {
	if out, err := pkg.Command("ufw", "status").Output(); err == nil && strings.Contains(string(out), "Status: active") {
		return true, "ufw 正在生效"
	}
	if out, err := pkg.Command("systemctl", "is-active", "firewalld").Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
		return true, "firewalld 正在运行"
	}
	if out, err := pkg.Command("nft", "list", "ruleset").Output(); err == nil {
		if conflict, detail := nftInputDropConflict(string(out)); conflict {
			return true, detail
		}
	}
	if out, err := pkg.Command("iptables", "-S").Output(); err == nil {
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
		if table != "inet "+tableName && hook == "input" && strings.Contains(t, "policy drop;") {
			return true, fmt.Sprintf("%s/%s 默认拒绝（nftables）", table, chain)
		}
	}
	return false, ""
}

// systemRulesSummary 系统防火墙只读摘要（供 UI 展示，不参与面板规则计算）。
func systemRulesSummary() []string {
	if out, err := pkg.Command("ufw", "status", "numbered").Output(); err == nil && strings.Contains(string(out), "Status: active") {
		return limitedLines(string(out), 40)
	}
	if out, err := pkg.Command("firewall-cmd", "--list-all").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return limitedLines(string(out), 40)
	}
	if out, err := pkg.Command("nft", "list", "ruleset").Output(); err == nil {
		return nftRulesSummary(string(out), 60)
	}
	if out, err := pkg.Command("iptables", "-S").Output(); err == nil {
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
			inZJ = strings.Contains(t, "inet "+tableName)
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

func isCompatDnatError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "syntax error") ||
		strings.Contains(msg, "expression of type") ||
		strings.Contains(msg, "unknown expression") ||
		strings.Contains(msg, "ct original") ||
		strings.Contains(msg, "operation not supported")
}
