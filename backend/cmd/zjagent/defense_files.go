package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zjpanel/backend/internal/agentproto"
)

type fileMark struct {
	Digest   string `json:"digest"`
	Owner    string `json:"owner"`
	Mode     string `json:"mode"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}
type fileBaseline struct {
	Scope string
	Files map[string]fileMark
}

func monitoredPaths(p defensePolicy) []string {
	paths := append(persistencePaths(), "/etc/passwd", "/etc/group", "/etc/shadow", "/etc/sudoers", "/etc/sudoers.d", "/etc/ssh", "/root/.ssh/authorized_keys")
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) > 5 && filepath.IsAbs(f[5]) && f[5] != "/" && f[5] != "/nonexistent" {
				paths = append(paths, filepath.Join(f[5], ".ssh", "authorized_keys"))
			}
		}
	}
	paths = append(paths, p.Watch...)
	paths = append(paths, p.WebRoots...)
	paths = append(paths, p.SiteRoots...)
	slices.Sort(paths)
	return slices.Compact(paths)
}
func underPath(name, dir string) bool {
	rel, e := filepath.Rel(dir, name)
	return e == nil && rel != "." && filepath.IsLocal(rel)
}
func underAny(name string, dirs []string) bool {
	for _, dir := range dirs {
		if underPath(name, dir) {
			return true
		}
	}
	return false
}

// 文件只在主机上取摘要；不上传文件内容、密钥或密码散列。
func collectFileMarks(ctx context.Context, paths, sites, explicit []string, prev fileBaseline, full bool) (fileBaseline, agentproto.MonitorStatus, []string) {
	next := fileBaseline{Scope: prev.Scope, Files: map[string]fileMark{}}
	var dirs []string
	state := agentproto.MonitorStatus{State: "ready"}
	var bytesRead int64
	for _, root := range paths {
		if ctx.Err() != nil || len(next.Files) >= 20000 || len(dirs) >= 4096 {
			state.Failed++
			break
		}
		_ = filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil || len(next.Files) >= 20000 || len(dirs) >= 4096 || bytesRead > 128<<20 {
				state.Failed++
				return filepath.SkipAll
			}
			if err != nil {
				if !os.IsNotExist(err) || name == root && (slices.Contains(explicit, name) || slices.Contains(sites, name)) {
					state.Failed++
				}
				return nil
			}
			// 单文件要监听父目录，才能在 passwd/shadow 原子替换后继续收到通知。
			if name == root && !d.IsDir() {
				dirs = append(dirs, filepath.Dir(root))
			}
			if name == stateDir || underPath(name, stateDir) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if name != root && webSkipDirs[d.Name()] {
					return filepath.SkipDir
				}
				dirs = append(dirs, name)
				return nil
			}
			if !d.Type().IsRegular() {
				if name == root && (slices.Contains(explicit, name) || slices.Contains(sites, name)) {
					state.Failed++
				}
				return nil
			}
			if underAny(name, sites) && !webExts[strings.ToLower(filepath.Ext(name))] && !slices.Contains([]string{".htaccess", ".user.ini"}, d.Name()) {
				return nil
			}
			st, err := d.Info()
			if err != nil || st.Size() > maxScriptSize {
				state.Failed++
				return nil
			}
			mark := fileMark{Owner: markOwner(st), Mode: fmt.Sprintf("%04o", st.Mode().Perm()), Size: st.Size(), Modified: st.ModTime().UnixNano()}
			old, found := prev.Files[name]
			if !full && found && old.Size == mark.Size && old.Modified == mark.Modified && old.Mode == mark.Mode && old.Owner == mark.Owner {
				next.Files[name] = old
				return nil
			}
			data, _, err := readRegular(name, maxScriptSize)
			if err != nil {
				state.Failed++
				return nil
			}
			bytesRead += int64(len(data))
			mark.Digest = contentDigest(data)
			next.Files[name] = mark
			return nil
		})
	}
	state.Checked = len(next.Files)
	state.Time = time.Now().Unix()
	if state.Checked == 0 {
		state.Failed++
	}
	if state.Failed > 0 {
		state.State = "partial"
		for path, old := range prev.Files {
			if _, ok := next.Files[path]; !ok {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					next.Files[path] = old
				}
			}
		}
	}
	slices.Sort(dirs)
	return next, state, slices.Compact(dirs)
}
func compareMarks(old, next fileBaseline, emit eventSink) {
	for name, mark := range next.Files {
		before, found := old.Files[name]
		kind := "file_changed"
		if !found {
			kind = "file_created"
		} else if before.Owner == mark.Owner && before.Mode == mark.Mode && before.Digest == mark.Digest {
			continue
		}
		evidence := map[string]any{"beforeMode": before.Mode, "afterMode": mark.Mode, "beforeOwner": before.Owner, "afterOwner": mark.Owner, "contentChanged": before.Digest != mark.Digest}
		if webExts[strings.ToLower(filepath.Ext(name))] {
			if b, _, err := readRegular(name, maxScriptSize); err == nil {
				r := inspectScript(b, mark.Digest)
				if len(r.Matches) > 0 {
					kind = "web_hit"
					evidence["matches"] = r.Matches
					evidence["digest"] = mark.Digest
				}
			}
		}
		sev := "warn"
		if kind == "web_hit" || strings.HasSuffix(name, "/authorized_keys") || name == "/etc/sudoers" {
			sev = "critical"
		}
		emit(map[string]any{"kind": kind, "path": name, "severity": sev, "evidence": evidence})
	}
	for name, old := range old.Files {
		if _, ok := next.Files[name]; !ok {
			emit(map[string]any{"kind": "file_removed", "path": name, "severity": "warn", "evidence": map[string]any{"beforeMode": old.Mode, "beforeOwner": old.Owner}})
		}
	}
}
func (c *client) monitorFiles(ctx context.Context) {
	name := filepath.Join(stateDir, "file-baseline.json")
	var prev fileBaseline
	if b, err := os.ReadFile(name); err == nil {
		_ = json.Unmarshal(b, &prev)
	}
	var lastFull time.Time
	watch := newFileWatch()
	defer watch.close()
	for ctx.Err() == nil {
		p := currentPolicy()
		if p.Enabled && p.Files {
			sites := append(slices.Clone(p.WebRoots), p.SiteRoots...)
			scope := contentDigest([]byte(strings.Join(append(slices.Clone(p.Watch), sites...), "\x00")))
			if prev.Scope != scope {
				prev = fileBaseline{Scope: scope}
				lastFull = time.Time{}
			}
			full := time.Since(lastFull) > 15*time.Minute
			run, cancel := context.WithTimeout(ctx, 15*time.Second)
			next, status, dirs := collectFileMarks(run, monitoredPaths(p), sites, p.Watch, prev, full)
			cancel()
			if full {
				lastFull = time.Now()
			}
			if !watch.reset(dirs) && status.Failed == 0 {
				status.State = "polling"
			}
			if ctx.Err() != nil {
				return
			}
			if currentPolicy().Hash() != p.Hash() {
				continue
			}
			if prev.Files != nil {
				compareMarks(prev, next, c.emitEvent)
			}
			if err := writeIfChanged(name, next); err != nil {
				status.Failed++
				status.State = "partial"
			}
			prev = next
			updateMonitor(func(h *defenseHealthReport) { h.Files = status })
		} else {
			watch.reset(nil)
		}
		if !watch.wait(ctx, 15*time.Second) {
			return
		}
	}
}
