package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	gnet "github.com/shirou/gopsutil/v4/net"
	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/firewall/runner"
)

func extendedAudit(kind string) (bool, string) {
	var fs findings
	switch kind {
	case "system_audit":
		fs = systemFindings()
	case "software_audit":
		fs = softwareFindings()
	case "docker_audit":
		containers, err := dockerInventory()
		if errors.Is(err, exec.ErrNotFound) {
			fs.add("docker.count", "", "", "docker", "na")
		} else if err != nil {
			fs.add("docker.count", "", "", "docker", "unknown")
		} else {
			fs.add("docker.count", strconv.Itoa(len(containers)), "", "docker", "info")
			for _, c := range containers {
				fs.test("docker.privileged", strconv.FormatBool(c.Privileged), "false", c.Name, !c.Privileged, "critical")
				fs.test("docker.network", c.Network, "bridge", c.Name, c.Network != "host", "warn")
				fs.test("docker.capabilities", strings.Join(c.Caps, ", "), "", c.Name, !slices.ContainsFunc(c.Caps, func(v string) bool {
					return slices.Contains([]string{"ALL", "SYS_ADMIN", "SYS_PTRACE", "NET_ADMIN"}, strings.TrimPrefix(v, "CAP_"))
				}), "warn")
				for _, m := range c.Mounts {
					if m.RW && (slices.Contains([]string{"/", "/etc", "/proc", "/sys", "/dev", "/root"}, m.Source) || strings.HasSuffix(m.Source, "/docker.sock")) {
						fs.add("docker.mount", m.Source, "ro", c.Name, "critical")
					}
				}
			}
		}
	}
	return auditPayload(fs)
}
func systemFindings() findings {
	var fs findings
	for _, r := range []struct{ id, path, want string }{
		{"system.aslr", "/proc/sys/kernel/randomize_va_space", "2"}, {"system.redirect", "/proc/sys/net/ipv4/conf/all/accept_redirects", "0"}, {"system.syn", "/proc/sys/net/ipv4/tcp_syncookies", "1"}, {"system.ptrace", "/proc/sys/kernel/yama/ptrace_scope", ">0"}, {"system.selinux", "/sys/fs/selinux/enforce", "1"}, {"system.apparmor", "/sys/module/apparmor/parameters/enabled", "Y"},
	} {
		b, err := os.ReadFile(r.path)
		if err != nil {
			fs.missing(r.id, r.path, err)
			continue
		}
		v := strings.TrimSpace(string(b))
		ok := v == r.want || r.want == ">0" && slices.Contains([]string{"1", "2", "3"}, v)
		fs.test(r.id, v, r.want, r.path, ok, "warn")
	}
	for _, name := range []string{"/etc/passwd", "/etc/group", "/etc/sudoers", "/etc/ssh/sshd_config"} {
		st, e := os.Stat(name)
		if e != nil {
			fs.missing("system.permission", name, e)
			continue
		}
		owner, _ := fileOwnerGroup(st)
		fs.test("system.permission", fmt.Sprintf("%04o %s", st.Mode().Perm(), owner), "root & 0022 = 0", name, owner == "root" && st.Mode().Perm()&0022 == 0, "critical")
	}
	// 只枚举常用二进制目录，不遍历挂载盘；提供清单而不是将标准 sudo 判为异常。
	var special []string
	for _, dir := range []string{"/usr/bin", "/usr/sbin", "/usr/local/bin", "/usr/local/sbin"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				fs.missing("system.suid", dir, err)
			}
			continue
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			st, err := entry.Info()
			if err != nil {
				continue
			}
			if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
				n := filepath.Join(dir, entry.Name())
				special = append(special, n)
				if st.Mode().Perm()&0022 != 0 {
					fs.add("system.suid", st.Mode().String(), "", n, "critical")
				}
			}
		}
	}
	fs.add("system.suid", strings.Join(special, ", "), "", "/usr/{,local/}{bin,sbin}", "info")
	if b, err := os.ReadFile("/etc/login.defs"); err != nil {
		fs.missing("password.age", "/etc/login.defs", err)
	} else {
		kv := map[string]string{}
		for _, l := range strings.Split(string(b), "\n") {
			cols := strings.Fields(l)
			if len(cols) > 1 {
				kv[cols[0]] = cols[1]
			}
		}
		for _, k := range []string{"PASS_MAX_DAYS", "PASS_WARN_AGE"} {
			v := kv[k]
			n, e := strconv.Atoi(v)
			if e != nil {
				fs.add("password.age", "", "", k, "unknown")
				continue
			}
			if k == "PASS_MAX_DAYS" {
				fs.test("password.age", v, "1–365", k, n > 0 && n <= 365, "warn")
			} else {
				fs.test("password.warn", v, ">=7", k, n >= 7, "warn")
			}
		}
	}
	for _, mod := range []string{"pam_pwquality.so", "pam_pwhistory.so", "pam_faillock.so"} {
		var sources []string
		for _, path := range []string{"/etc/pam.d/common-auth", "/etc/pam.d/common-password", "/etc/pam.d/system-auth", "/etc/pam.d/password-auth", "/etc/pam.d/sshd"} {
			if b, e := os.ReadFile(path); e == nil {
				for _, l := range strings.Split(string(b), "\n") {
					pre, _, _ := strings.Cut(l, "#")
					if strings.Contains(pre, mod) {
						sources = append(sources, path)
						break
					}
				}
			}
		}
		state := "info"
		if len(sources) == 0 {
			state = "unknown"
		}
		fs.add("password.pam", strings.Join(sources, ", "), "", mod, state)
	}
	for _, unit := range []string{"systemd-journald", "rsyslog", "auditd", "telnet.socket", "vsftpd"} {
		out, err := auditRun("systemctl", "show", "-p", "LoadState", "-p", "ActiveState", unit)
		kv := configFields(out, "=")
		state := "info"
		switch {
		case err != nil || kv["activestate"] == "":
			state = "unknown"
		case kv["loadstate"] == "not-found":
			state = "na"
		case unit == "auditd" && kv["activestate"] != "active":
			state = "warn"
		case (unit == "telnet.socket" || unit == "vsftpd") && kv["activestate"] == "active":
			state = "warn"
		}
		fs.add("system.service", kv["activestate"], "", unit, state)
	}
	return fs
}

func softwareFindings() findings {
	var fs findings
	// 只看本机软件仓库快照。绝不自动联网更新缓存或把“缓存无更新”推断成无漏洞。
	name := "apt"
	args := []string{"list", "--upgradable"}
	if _, err := exec.LookPath(name); err != nil {
		name = "dnf"
		args = []string{"--cacheonly", "--quiet", "updateinfo", "list", "--security"}
	}
	text, err := auditRun(name, args...)
	if err != nil {
		fs.add("software.updates", "", "", name, "unknown")
		return fs
	}
	var updates []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "Listing") {
			continue
		}
		updates = append(updates, l)
	}
	fs.add("software.cache", strconv.Itoa(len(updates)), "", name, "info")
	for i, l := range updates {
		if i >= 200 {
			fs.add("software.updates", "200+", "", name, "partial")
			break
		}
		risk := "info"
		if name == "dnf" || strings.Contains(l, "-security") {
			risk = "warn"
		}
		fs.add("software.updates", l, "", name, risk)
	}
	return fs
}

type containerInfo struct {
	Name       string
	Network    string
	Privileged bool
	Caps       []string
	Mounts     []struct {
		Source string
		RW     bool
	}
	Ports map[string][]struct {
		HostIP   string
		HostPort string
	}
}

func dockerInventory() ([]containerInfo, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, err
	}
	// 固定使用本机 socket，模板只取审计需要的字段，不读取容器环境变量。
	const host = "unix:///var/run/docker.sock"
	out, err := auditRun("docker", "-H", host, "ps", "--quiet")
	if err != nil || out == "" {
		return nil, err
	}
	ids := strings.Fields(out)
	if len(ids) > 1024 {
		return nil, fmt.Errorf("docker.limit")
	}
	const format = `{"Name":{{json .Name}},"Network":{{json .HostConfig.NetworkMode}},"Privileged":{{json .HostConfig.Privileged}},"Caps":{{json .HostConfig.CapAdd}},"Mounts":{{json .Mounts}},"Ports":{{json .NetworkSettings.Ports}}}`
	text, err := auditRun("docker", append([]string{"-H", host, "inspect", "--type", "container", "--format", format}, ids...)...)
	if err != nil {
		return nil, err
	}
	var result []containerInfo
	for _, l := range strings.Split(text, "\n") {
		var c containerInfo
		if err = json.Unmarshal([]byte(l), &c); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, nil
}

type listener struct {
	Addr, Proto, Process string
	Port                 int
}

func activeListeners(conns []gnet.ConnectionStat) []listener {
	var ports []listener
	for _, c := range conns {
		proto := "tcp"
		if c.Type == syscall.SOCK_DGRAM && c.Raddr.Port == 0 {
			proto = "udp"
		} else if c.Status != "LISTEN" {
			continue
		}
		if c.Laddr.Port == 0 {
			continue
		}
		name, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", c.Pid))
		ports = append(ports, listener{c.Laddr.IP, proto, strings.TrimSpace(string(name)), int(c.Laddr.Port)})
	}
	return ports
}

type accessSnapshot struct {
	Managed   firewall.ManagedState `json:"managed"`
	Drift     bool                  `json:"drift"`
	Conflict  bool                  `json:"conflict"`
	Forward   []string              `json:"forwardChain"`
	Effective *struct {
		Enabled  bool              `json:"enabled"`
		Rules    []firewall.Rule   `json:"rules"`
		SSH      []int             `json:"sshPorts"`
		Panel    int               `json:"panelPort"`
		Settings firewall.Settings `json:"settings"`
	} `json:"effective"`
}

// pf_allow 是 INPUT 上的额外放行，不是拒绝规则，也不适用于 Docker DNAT。
// 只识别转发模块输出的表达式；nft 会省略能由 saddr/daddr 推导的地址族。
var forwardAccept = regexp.MustCompile(`^(?:meta nfproto (ipv[46]) )?(?:(ip6?) daddr (\S+) )?(?:(ip6?) saddr (\{ [^}]+ \}|[\da-fA-F:./-]+) )?(tcp|udp) dport (\d+) accept$`)

func (s accessSnapshot) forwardAccess(ip netip.Addr, l listener) string {
	if strings.HasPrefix(l.Process, "docker:") {
		return ""
	}
	// readForwardChain 只在整条链读完后返回非 nil 切片；不能把读取失败当成空链。
	if s.Forward == nil {
		return "unknown"
	}
	access := ""
	for _, line := range s.Forward {
		m := forwardAccept.FindStringSubmatch(line)
		if m == nil {
			if strings.Contains(line, fmt.Sprintf("%s dport %d ", l.Proto, l.Port)) {
				return "unknown"
			}
			continue
		}
		if m[6] != l.Proto || m[7] != strconv.Itoa(l.Port) {
			continue
		}
		if ip.Is6() && (m[1] == "ipv4" || m[2] == "ip" || m[4] == "ip") || ip.Is4() && (m[1] == "ipv6" || m[2] == "ip6" || m[4] == "ip6") {
			continue
		}
		if m[3] != "" {
			dst, err := netip.ParseAddr(m[3])
			if err != nil {
				return "unknown"
			}
			if dst.IsLoopback() || dst.IsPrivate() || !ip.IsUnspecified() && ip != dst {
				continue
			}
		}
		// 转发模块把单个 CIDR 也写成匿名集合，nft 回读时也可能省略花括号。
		switch sourceAccess(strings.Trim(m[5], "{} "), ip.Is6()) {
		case "allowed":
			return "forward"
		case "sources":
			access = "forwardRestricted"
		default:
			return "unknown"
		}
	}
	return access
}

func sourceAccess(s string, v6 bool) string {
	if s == "" {
		return "allowed"
	}
	items, err := firewall.SplitSources(s)
	if err != nil || len(items) == 0 {
		return "unknown"
	}
	result := "restricted"
	for _, a := range items {
		if strings.Contains(a, ":") != v6 {
			continue
		}
		if strings.HasSuffix(a, "/0") {
			return "allowed"
		}
		result = "sources"
	}
	return result
}

func (s accessSnapshot) classify(l listener) string {
	ip, err := netip.ParseAddr(l.Addr)
	if err != nil {
		return "unknown"
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return "local"
	}
	if ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return "private"
	}
	p := s.Effective
	if s.Drift || s.Conflict || p == nil || !p.Enabled || !s.Managed.ProtocolScoped || s.Managed.Panic || !s.Managed.ProtectedKnown || !slices.Contains([]string{firewall.StatusActive, firewall.StatusRolledBack}, s.Managed.Status) {
		return "unknown"
	}
	forward := s.forwardAccess(ip, l)
	if forward == "forward" {
		return forward
	}
	if l.Proto == "tcp" {
		var control firewall.Access
		if l.Port == 22 || slices.Contains(p.SSH, l.Port) {
			control = p.Settings.SSH
		}
		if l.Port == p.Panel {
			control = p.Settings.Panel
		}
		if control.Mode != "" {
			if forward != "" {
				return forward
			}
			if control.Mode == "internal" {
				return "restricted"
			}
			if control.Mode == "sources" && control.Sources != "" {
				return sourceAccess(control.Sources, ip.Is6())
			}
			return "unknown"
		}
		if slices.Contains(s.Managed.ProtectedTCP, l.Port) {
			return "management"
		}
	}
	result := "restricted"
	if forward != "" {
		result = forward
	}
	for _, r := range p.Rules {
		if !r.Enabled || r.Proto != l.Proto && r.Proto != "both" {
			continue
		}
		if r.PortSpec != "" {
			lo, hi, e := firewall.ParsePortSpec(r.PortSpec)
			if e != nil {
				return "unknown"
			}
			if l.Port < lo || l.Port > hi {
				continue
			}
		}
		switch sourceAccess(r.SourceCIDR, ip.Is6()) {
		case "allowed":
			return "allowed"
		case "unknown":
			return "unknown"
		case "sources":
			if forward != "unknown" {
				result = "sources"
			}
		}
	}
	return result
}
func exposureAudit() (bool, string) {
	var fs findings
	conns, err := gnet.Connections("inet")
	ports := activeListeners(conns)
	if err != nil || len(ports) == 0 {
		fs.add("network.listener", "", "", "/proc/net", "unknown")
	}
	if containers, err := dockerInventory(); err == nil {
		for _, c := range containers {
			for target, bindings := range c.Ports {
				_, proto, _ := strings.Cut(target, "/")
				for _, a := range bindings {
					port, e := strconv.Atoi(a.HostPort)
					if e == nil {
						ports = append(ports, listener{a.HostIP, proto, "docker:" + c.Name + " → " + target, port})
					}
				}
			}
		}
	} else if !errors.Is(err, exec.ErrNotFound) {
		fs.add("docker.count", "", "", "docker", "unknown")
	}
	st := firewallRunner().Status(runner.StatusOpts{})
	raw, _ := json.Marshal(st)
	var s accessSnapshot
	_ = json.Unmarshal(raw, &s)
	state := "info"
	if st["active"] != true {
		state = "warn"
	}
	if s.Drift || s.Conflict || st["backend"] == "none" {
		state = "unknown"
	}
	fs.add("network.firewall", fmt.Sprintf("%v · %s · drift=%t · conflict=%t", st["backend"], s.Managed.Status, s.Drift, s.Conflict), "", "", state)
	slices.SortFunc(ports, func(a, b listener) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Proto+a.Addr+a.Process, b.Proto+b.Addr+b.Process)
	})
	for i, l := range slices.Compact(ports) {
		if i >= 1500 {
			fs.add("network.listener", "1500+", "", "", "partial")
			break
		}
		access := s.classify(l)
		risk := "info"
		v := l.Process
		if access == "unknown" {
			risk = "unknown"
		}
		if r, ok := riskyPorts[l.Port]; ok && l.Proto == "tcp" {
			v += " · " + r.Name
			switch access {
			case "forward", "allowed", "management":
				risk = r.Risk
			case "unknown":
				risk = "warn"
			}
		}
		f := fs.add("network.listener", v, "", net.JoinHostPort(l.Addr, strconv.Itoa(l.Port))+"/"+l.Proto, risk)
		f.Access = access
	}
	return auditPayload(fs)
}
