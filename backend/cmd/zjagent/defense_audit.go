package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/pkg"
)

func loginSessionsCmd() (bool, string) {
	text, err := auditRun("who")
	if err != nil {
		return false, err.Error()
	}
	var sessions []map[string]string
	for _, line := range strings.Split(text, "\n") {
		cols := strings.Fields(line)
		if len(cols) < 4 {
			continue
		}
		sessions = append(sessions, map[string]string{"user": cols[0], "tty": cols[1], "since": cols[2] + " " + cols[3], "source": strings.Trim(strings.Join(cols[4:], " "), "()")})
	}
	b, _ := json.Marshal(sessions)
	return true, string(b)
}

type finding = agentproto.Finding
type findings []finding

func (f *findings) add(id, value, expected, source, risk string) *finding {
	item := finding{ID: id, Value: value, Expected: expected, Source: source, Risk: risk}
	*f = append(*f, item)
	return &(*f)[len(*f)-1]
}
func (f *findings) test(id, value, expected, source string, ok bool, risk string) *finding {
	if ok {
		risk = "ok"
	}
	return f.add(id, value, expected, source, risk)
}
func (f *findings) missing(id, source string, err error) {
	state := "unknown"
	if os.IsNotExist(err) {
		state = "na"
	}
	f.add(id, "", "", source, state)
}
func auditPayload(list []finding) (bool, string) { return reportAudit(list, nil) }
func reportAudit(list []finding, coverage *agentproto.ScanCoverage) (bool, string) {
	r := agentproto.AuditResult{CheckedAt: time.Now().UTC(), Findings: list, Coverage: coverage}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		kv := configFields(string(b), "=")
		r.Platform = strings.Trim(kv["pretty_name"], "\"")
	}
	r.Assess()
	b, err := json.Marshal(&r)
	if err != nil {
		return false, err.Error()
	}
	return true, string(b)
}

// 审计命令只用固定程序和参数，不经 shell；对输出大小与耗时都设上限。
func auditRun(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := pkg.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(stdout, (2<<20)+1))
	if len(b) > 2<<20 {
		cancel()
		err = fmt.Errorf("audit.limit")
	}
	if e := cmd.Wait(); err == nil {
		err = e
	}
	return strings.TrimSpace(string(b)), err
}
func configFields(text, sep string) map[string]string {
	kv := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, sep)
		if ok {
			kv[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	return kv
}

// 使用守护进程自己的解析器解析 Include / 默认值。-C 的结论只代表给定连接上下文。
func sshAudit() (bool, string) {
	var fs findings
	out, err := auditRun("sshd", "-T")
	if err != nil || out == "" {
		fs.add("ssh.effective", "", "", "sshd -T", "unknown")
		return auditPayload(fs)
	}
	fs = sshFindings(out, "sshd -T")
	root, err := auditRun("sshd", "-T", "-C", "user=root,host=localhost,addr=127.0.0.1")
	if err != nil || root == "" {
		fs.add("ssh.rootContext", "", "", "root@127.0.0.1", "unknown")
	} else {
		kv := configFields(root, " ")
		value := kv["permitrootlogin"] + " / " + kv["passwordauthentication"]
		if kv["permitrootlogin"] == "" || kv["passwordauthentication"] == "" {
			fs.add("ssh.rootContext", "", "", "root@127.0.0.1", "unknown")
		} else {
			fs.test("ssh.rootContext", value, "not yes / yes", "root@127.0.0.1", value != "yes / yes", "critical")
		}
	}
	return auditPayload(fs)
}
func sshFindings(text, source string) findings {
	kv := configFields(text, " ")
	var fs findings
	for _, r := range []struct{ key, want, risk string }{
		{"permitrootlogin", "no | prohibit-password", "critical"}, {"passwordauthentication", "no", "warn"}, {"maxauthtries", "<= 4", "warn"}, {"permitemptypasswords", "no", "critical"}, {"pubkeyauthentication", "yes", "warn"}, {"port", "", "info"}, {"kbdinteractiveauthentication", "", "info"},
	} {
		v := kv[r.key]
		risk := r.risk
		switch r.key {
		case "maxauthtries":
			n, e := strconv.Atoi(v)
			if e != nil || n < 1 {
				risk = "unknown"
			} else if n <= 4 {
				risk = "ok"
			}
		case "permitrootlogin":
			if slices.Contains([]string{"prohibit-password", "without-password", "no", "forced-commands-only"}, v) {
				risk = "ok"
			} else if v != "yes" {
				risk = "unknown"
			} else if kv["passwordauthentication"] == "no" {
				risk = "warn"
			}
		default:
			if v == r.want {
				risk = "ok"
			}
		}
		if v == "" {
			risk = "unknown"
		}
		fs.add("ssh."+r.key, v, r.want, source, risk)
	}
	return fs
}

func accountsAudit() (bool, string) {
	var fs findings
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return false, err.Error()
	}
	uid0, login, homes := []string{}, []string{}, []string{}
	valid := 0
	for _, line := range strings.Split(string(b), "\n") {
		a := strings.Split(line, ":")
		if len(a) < 7 {
			continue
		}
		if _, err := strconv.ParseUint(a[2], 10, 32); err != nil || a[0] == "" {
			continue
		}
		valid++
		if a[2] == "0" {
			uid0 = append(uid0, a[0])
		}
		if a[2] != "0" && a[6] != "" && !slices.Contains([]string{"false", "nologin"}, filepath.Base(a[6])) {
			login = append(login, a[0])
		}
		if filepath.IsAbs(a[5]) && a[5] != "/" && a[5] != "/nonexistent" && !slices.Contains(homes, a[5]) {
			homes = append(homes, a[5])
		}
	}
	if valid == 0 {
		fs.add("account.uid0", "", "root", "/etc/passwd", "unknown")
		fs.add("account.login", "", "", "/etc/passwd", "unknown")
	} else {
		fs.test("account.uid0", strings.Join(uid0, ", "), "root", "/etc/passwd", len(uid0) == 1 && uid0[0] == "root", "critical")
		fs.add("account.login", strings.Join(login, ", "), "", "/etc/passwd", "info")
	}
	shadow := "/etc/shadow"
	if st, e := os.Stat(shadow); e == nil {
		o, g := fileOwnerGroup(st)
		m := st.Mode().Perm()
		f := fs.test("account.shadow", fmt.Sprintf("%04o %s:%s", m, o, g), "≤0640 root:shadow|root", shadow, shadowPermOK(m, o, g), "critical")
		if f.Risk == "critical" && o == "root" && (g == "root" || g == "shadow") {
			f.Fix = "permissions"
		}
	} else {
		fs.add("account.shadow", "", "", shadow, "unknown")
	}
	sb, se := os.ReadFile(shadow)
	fs = append(fs, shadowFindings(sb, se, time.Now())...)
	sudo := []string{"/etc/sudoers"}
	more, e := filepath.Glob("/etc/sudoers.d/*")
	sudo = append(sudo, more...)
	var names []string
	read, failed := 0, e != nil
	if _, e := os.ReadDir("/etc/sudoers.d"); e != nil && !os.IsNotExist(e) {
		failed = true
	}
	for _, name := range sudo {
		data, e := os.ReadFile(name)
		if e != nil {
			if !os.IsNotExist(e) {
				failed = true
			}
			continue
		}
		read++
		for _, l := range strings.Split(string(data), "\n") {
			part, _, _ := strings.Cut(l, "#")
			if strings.Contains(part, "NOPASSWD:") {
				names = append(names, filepath.Base(name))
				break
			}
		}
	}
	if read == 0 && !failed {
		fs.add("account.sudo", "", "", "/etc/sudoers", "na")
	} else if read > 0 {
		fs.test("account.sudo", strings.Join(names, ", "), "", "/etc/sudoers*", len(names) == 0, "warn")
	}
	if failed {
		fs.add("account.sudo", "", "", "/etc/sudoers*", "unknown")
	}
	for _, home := range homes {
		for _, path := range []string{filepath.Join(home, ".ssh"), filepath.Join(home, ".ssh", "authorized_keys")} {
			st, err := os.Lstat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil || st.Mode()&os.ModeSymlink != 0 {
				fs.add("account.keys", "", "", path, "unknown")
				continue
			}
			m := st.Mode().Perm()
			f := fs.test("account.keys", fmt.Sprintf("%04o", m), "& 0022 = 0", path, m&0022 == 0, "critical")
			if f.Risk == "critical" && st.Mode().IsRegular() && filepath.Base(path) == "authorized_keys" {
				f.Fix = "permissions"
			}
		}
	}
	return auditPayload(fs)
}

func shadowFindings(b []byte, err error, now time.Time) findings {
	var fs findings
	var empty, expired, stale []string
	valid := 0
	for _, l := range strings.Split(string(b), "\n") {
		a := strings.Split(l, ":")
		if len(a) < 8 {
			continue
		}
		valid++
		if a[1] == "" {
			empty = append(empty, a[0])
		}
		if strings.HasPrefix(a[1], "!") || strings.HasPrefix(a[1], "*") {
			continue
		}
		today := now.Unix() / 86400
		if expiry, e := strconv.ParseInt(a[7], 10, 64); e == nil && expiry > 0 && expiry <= today {
			expired = append(expired, a[0])
		}
		if last, e := strconv.ParseInt(a[2], 10, 64); e == nil && last > 0 && today-last > 365 {
			stale = append(stale, a[0])
		}
	}
	if err != nil || valid == 0 {
		fs.add("account.empty", "", "", "/etc/shadow", "unknown")
		return fs
	}
	fs.test("account.empty", strings.Join(empty, ", "), "0", "/etc/shadow", len(empty) == 0, "critical")
	fs.test("account.expired", strings.Join(expired, ", "), "0", "/etc/shadow", len(expired) == 0, "warn")
	fs.test("account.age", strings.Join(stale, ", "), "≤365d", "/etc/shadow", len(stale) == 0, "warn")
	return fs
}

func persistenceAudit() (bool, string) {
	fs := findings{}
	checked := 0
	for _, p := range persistencePaths() {
		info, e := os.Lstat(p)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			fs.missing("startup.items", p, e)
			continue
		}
		files := []string{p}
		if info.IsDir() {
			files = nil
			entries, e := os.ReadDir(p)
			if e != nil {
				fs.missing("startup.items", p, e)
				continue
			}
			for _, ent := range entries {
				if ent.Type().IsRegular() {
					files = append(files, filepath.Join(p, ent.Name()))
				}
			}
		}
		for _, name := range files {
			st, e := os.Lstat(name)
			if e != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
				fs.add("startup.items", "", "", name, "unknown")
				continue
			}
			data, e := os.ReadFile(name)
			if e != nil {
				fs.add("startup.items", "", "", name, "unknown")
				continue
			}
			checked++
			if strings.HasSuffix(name, ".service") && time.Since(st.ModTime()) < 7*24*time.Hour {
				fs.add("startup.recent", st.ModTime().UTC().Format(time.RFC3339), "", name, "info")
			}
			for i, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				if name == "/etc/ld.so.preload" {
					fs.add("startup.preload", "", "", name, "warn")
					break
				}
				if strings.HasSuffix(name, ".service") && !strings.HasPrefix(line, "Exec") {
					continue
				}
				// 只展示文件和行号；命令行可能含业务凭据。单个正常工具名不足以判为高危。
				if suspiciousRe.MatchString(line) {
					risk := "info"
					if strings.Contains(line, "/dev/tcp") || strings.Contains(line, "/dev/shm/") || strings.Contains(line, "/tmp/") || strings.Contains(line, "|") {
						risk = "warn"
					}
					fs.add("startup.review", strconv.Itoa(i+1), "", name, risk)
					break
				}
			}
		}
	}
	state := "ok"
	if checked == 0 {
		state = "unknown"
	}
	fs.add("startup.items", strconv.Itoa(checked), "", "", state)
	return auditPayload(fs)
}
func persistencePaths() []string {
	return []string{"/etc/crontab", "/etc/rc.local", "/etc/ld.so.preload", "/etc/cron.d", "/var/spool/cron", "/var/spool/cron/crontabs", "/etc/profile.d", "/etc/systemd/system"}
}
