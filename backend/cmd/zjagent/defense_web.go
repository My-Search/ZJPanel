package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/agentproto"
)

const webRuleVersion = 2
const maxScriptSize = 2 << 20

var webScanMu sync.Mutex

type scriptResult struct {
	Digest   string   `json:"digest"`
	Matches  []string `json:"matches,omitempty"`
	Critical bool     `json:"critical,omitempty"`
}
type scriptCache struct {
	Version int
	Results map[string]scriptResult
}

func scriptRoots(p defensePolicy) []string {
	// 自定义目录优先；无自定义目录时仍覆盖老版本的约定位置。
	roots := p.WebRoots
	if len(roots) == 0 {
		roots = webRoots
	}
	all := append(slices.Clone(p.SiteRoots), roots...)
	out := []string{}
	for _, dir := range all {
		if !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}
func readRegular(name string, limit int64) ([]byte, os.FileInfo, error) {
	st, err := os.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, nil, fmt.Errorf("not eligible")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, nil, fmt.Errorf("file changed")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	last, err := f.Stat()
	if err != nil || last.ModTime() != st.ModTime() || int64(len(b)) != st.Size() {
		return nil, nil, fmt.Errorf("file changed")
	}
	return b, st, nil
}
func contentDigest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func inspectScript(b []byte, digest string) scriptResult {
	r := scriptResult{Digest: digest}
	for _, p := range webPatterns {
		if p.re.Match(b) {
			r.Matches = append(r.Matches, p.label)
			if p.risk == "critical" {
				r.Critical = true
			}
		}
	}
	if len(r.Matches) > 1 {
		r.Critical = true
	}
	return r
}
func webshellAudit() (bool, string) {
	if !webScanMu.TryLock() {
		return false, "scan.busy"
	}
	defer webScanMu.Unlock()
	pol := currentPolicy()
	cacheName := filepath.Join(stateDir, "web-cache.json")
	var cache scriptCache
	if b, err := os.ReadFile(cacheName); err == nil {
		_ = json.Unmarshal(b, &cache)
	}
	if cache.Version != webRuleVersion {
		cache = scriptCache{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	progress := func(c agentproto.ScanCoverage) { updateMonitor(func(h *defenseHealthReport) { h.Scan = &c }) }
	c, fs, next := scanWeb(ctx, pol, cache, progress)
	if len(next.Results) > 0 {
		if err := writeIfChanged(cacheName, next); err != nil {
			fs.add("web.cache", "", "", cacheName, "unknown")
		}
	}
	progress(c)
	return reportAudit(fs, &c)
}
func scanWeb(ctx context.Context, p defensePolicy, prev scriptCache, progress func(agentproto.ScanCoverage)) (agentproto.ScanCoverage, findings, scriptCache) {
	c := agentproto.ScanCoverage{Running: true}
	progress(c)
	next := scriptCache{Version: webRuleVersion, Results: map[string]scriptResult{}}
	var fsList findings
	explicit := append(slices.Clone(p.SiteRoots), p.WebRoots...)
	for _, root := range scriptRoots(p) {
		if c.Truncated {
			break
		}
		st, err := os.Lstat(root)
		if os.IsNotExist(err) && !slices.Contains(explicit, root) {
			continue
		}
		if err != nil || !st.IsDir() {
			c.Unreadable++
			fsList.add("web.root", "", "", root, "unknown")
			continue
		}
		c.Roots++
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
			if ctx.Err() != nil || c.Checked >= 100000 || len(fsList) >= 500 || c.Visited >= 500000 {
				c.Truncated = true
				return filepath.SkipAll
			}
			if e != nil {
				c.Unreadable++
				return nil
			}
			if d.IsDir() {
				if path != root && webSkipDirs[d.Name()] {
					c.Skipped++
					return filepath.SkipDir
				}
				return nil
			}
			if _, seen := next.Results[path]; seen {
				return nil
			}
			c.Visited++
			if c.Visited%250 == 0 {
				progress(c)
			}
			if !webExts[strings.ToLower(filepath.Ext(path))] {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				c.Unreadable++
				return nil
			}
			if !info.Mode().IsRegular() || info.Size() > maxScriptSize {
				c.Skipped++
				return nil
			}
			b, _, err := readRegular(path, maxScriptSize)
			if err != nil {
				c.Unreadable++
				return nil
			}
			digest := contentDigest(b)
			result, found := prev.Results[path]
			// 仅复用同规则版本、同内容的分析，不信任可被还原的 mtime。
			if found && prev.Version == webRuleVersion && result.Digest == digest {
				c.Cached++
			} else {
				result = inspectScript(b, digest)
			}
			next.Results[path] = result
			c.Checked++
			if len(result.Matches) > 0 {
				risk := "warn"
				if result.Critical {
					risk = "critical"
				}
				f := fsList.add("web.hit", strings.Join(result.Matches, ", "), "", path, risk)
				f.Digest = digest
				f.Fix = "quarantine"
			}
			return nil
		})
	}
	c.Running = false
	state := "ok"
	if c.Checked == 0 {
		state = "unknown"
	} else if c.Truncated || c.Skipped+c.Unreadable > 0 {
		state = "partial"
	}
	fsList.add("web.coverage", fmt.Sprintf("%d / %d · v%d", c.Checked, c.Visited, webRuleVersion), "", strings.Join(scriptRoots(p), ", "), state)
	return c, fsList, next
}
