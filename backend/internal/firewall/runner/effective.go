package runner

import (
	"bufio"
	"os"
	"slices"
	"strconv"
	"strings"

	"zjpanel/backend/internal/firewall"
)

type ruleHits struct {
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

// 从同一份内核回读中取数。没有计数器（升级前的快照）与零命中分开。
func readCounters(dump string, size int) map[int]ruleHits {
	out := make(map[int]ruleHits)
	for _, line := range strings.Split(dump, "\n") {
		m := ruleCounter.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		i, err := strconv.Atoi(m[3])
		if err != nil || i >= size {
			continue
		}
		packets, _ := strconv.ParseUint(m[1], 10, 64)
		bytes, _ := strconv.ParseUint(m[2], 10, 64)
		hits := out[i]
		hits.Packets += packets
		hits.Bytes += bytes
		out[i] = hits
	}
	return out
}

// RefreshForwardChain 整表替换时的回执早于端口转发模块补链。补链结束后
// 单独回读这一条链，即使刷新失败也不能向页面返回重建时的空链。
func RefreshForwardChain(status map[string]any, refresh func() error) error {
	err := refresh()
	dump, _ := nftRun("list", "chain", "inet", tableName, "pf_allow")
	status["forwardChain"] = readForwardChain(dump)
	return err
}

// pf_allow 独立刷新，不能从映射配置或整表快照推断当前的内核放行。
func readForwardChain(dump string) []string {
	var rules []string
	for _, line := range strings.Split(dump, "\n") {
		line = strings.TrimSpace(line)
		if rules == nil {
			if line == "chain pf_allow {" {
				rules = []string{}
			}
		} else if line == "}" {
			return rules
		} else if line != "" {
			rules = append(rules, line)
		}
	}
	return nil
}

// 只读本网络命名空间的套接字，不发连接；没有本机套接字不能推断 DNAT 不可达。
func boundPorts() map[string][]int {
	out := make(map[string][]int)
	for proto, state := range map[string]string{"tcp": "0A", "udp": "07"} {
		var ports []int
		for _, suffix := range []string{"", "6"} {
			f, err := os.Open("/proc/net/" + proto + suffix)
			if err != nil {
				continue
			}
			scan := bufio.NewScanner(f)
			for scan.Scan() {
				fields := strings.Fields(scan.Text())
				if len(fields) < 4 || fields[3] != state {
					continue
				}
				_, port, _ := strings.Cut(fields[1], ":")
				if p, err := strconv.ParseUint(port, 16, 16); err == nil && p != 0 {
					ports = append(ports, int(p))
				}
			}
			_ = f.Close()
			if scan.Err() == nil && ports == nil {
				ports = []int{}
			}
		}
		slices.Sort(ports)
		out[proto] = slices.Compact(ports)
	}
	return out
}

func effectivePolicy(st *State, snap *Snapshot, drift bool, dump string) map[string]any {
	if snap == nil || st == nil || drift || st.Panic || st.Status == firewall.StatusFailed {
		return nil
	}
	if snap.Enabled && (!firewall.ProtocolScoped(snap.Script) || len(snap.SSHPorts) == 0 && len(snap.ProtectedTCPPorts) == 0) {
		return nil // 旧快照缺失协议或保护端口信息，不能拿当前探测值冒充已核验结果。
	}
	rev := st.AppliedRevision
	if st.Status == firewall.StatusPending {
		rev = st.Revision
	}
	panelPort := 0
	if snap.LocalMode {
		panelPort = snap.PanelPort
	}
	return map[string]any{
		"revision": rev, "enabled": snap.Enabled, "settings": snap.Settings,
		"panelPort": panelPort, "sshPorts": snap.SSHPorts,
		"rules": snap.Rules, "hits": readCounters(dump, len(snap.Rules)),
	}
}
