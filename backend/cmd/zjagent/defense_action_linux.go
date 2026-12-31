//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// 不接受任意 chmod、删除或 shell。面板先绑定审计证据，Agent 再校验当前文件与变更前提。
type recovery struct {
	ID     string    `json:"id"`
	Kind   string    `json:"kind"`
	Source string    `json:"source"`
	Time   time.Time `json:"time"`
	Mode   uint32    `json:"mode"`
	Target uint32    `json:"target"`
	Digest string    `json:"digest"`
	Device uint64    `json:"device"`
	Inode  uint64    `json:"inode"`
	Owner  uint32    `json:"owner"`
	Group  uint32    `json:"group"`
}

var recoveryMu sync.Mutex
var recoveryID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func defenseActionCmd(p map[string]any) (bool, string) {
	recoveryMu.Lock()
	defer recoveryMu.Unlock()
	action := str(p["action"])
	dir := filepath.Join(stateDir, "recovery")
	if action == "list" {
		list := []map[string]any{}
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			return false, err.Error()
		}
		for _, entry := range entries {
			id := strings.TrimSuffix(entry.Name(), ".json")
			if !recoveryID.MatchString(id) || entry.Name() != id+".json" {
				continue
			}
			r, err := readRecovery(dir, id)
			if err != nil {
				return false, err.Error()
			}
			list = append(list, map[string]any{"id": r.ID, "source": r.Source, "kind": r.Kind, "time": r.Time, "mode": fmt.Sprintf("%04o", r.Mode), "target": fmt.Sprintf("%04o", r.Target)})
		}
		b, _ := json.Marshal(list)
		return true, string(b)
	}
	if p["confirm"] != true {
		return false, "action.confirm"
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err.Error()
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return false, "action.storage"
	}
	var r recovery
	if action == "restore" {
		r, err = readRecovery(dir, str(p["id"]))
	} else {
		r, err = prepareRecovery(action, str(p["source"]), str(p["digest"]), str(p["value"]))
	}
	if err != nil {
		return false, err.Error()
	}
	if err = applyRecovery(dir, r, action == "restore"); err != nil {
		return false, err.Error()
	}
	return true, r.ID
}
func readRecovery(dir, id string) (recovery, error) {
	var r recovery
	if !recoveryID.MatchString(id) {
		return r, errors.New("action.id")
	}
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return r, err
	}
	if json.Unmarshal(data, &r) != nil || r.ID != id || !filepath.IsAbs(r.Source) || (r.Kind != "quarantine" && r.Kind != "permissions") {
		return r, errors.New("action.record")
	}
	return r, nil
}
func prepareRecovery(kind, path, digest, value string) (recovery, error) {
	var r recovery
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || underPath(path, stateDir) {
		return r, errors.New("action.source")
	}
	switch kind {
	case "quarantine":
		if !webExts[strings.ToLower(filepath.Ext(path))] || !underAny(path, scriptRoots(currentPolicy())) {
			return r, errors.New("action.source")
		}
	case "permissions":
		if path != "/etc/shadow" && !strings.HasSuffix(path, "/.ssh/authorized_keys") {
			return r, errors.New("action.source")
		}
	default:
		return r, errors.New("action.kind")
	}
	file, st, err := openEvidence(path)
	if err != nil {
		return r, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxScriptSize+1))
	if err != nil || int64(len(data)) != st.Size {
		return r, errors.New("action.changed")
	}
	r = recovery{ID: eventID(), Kind: kind, Source: path, Time: time.Now().UTC(), Mode: st.Mode & 0777, Device: uint64(st.Dev), Inode: st.Ino, Owner: st.Uid, Group: st.Gid, Digest: contentDigest(data)}
	if kind == "quarantine" {
		if digest != r.Digest || len(inspectScript(data, digest).Matches) == 0 {
			return r, errors.New("action.changed")
		}
	} else {
		if !strings.HasPrefix(value, fmt.Sprintf("%04o", r.Mode)) {
			return r, errors.New("action.changed")
		}
		r.Target = r.Mode & 0600
		if path == "/etc/shadow" {
			info, e := file.Stat()
			if e != nil {
				return r, e
			}
			owner, group := fileOwnerGroup(info)
			if st.Uid != 0 || owner != "root" || (group != "root" && group != "shadow") || value != fmt.Sprintf("%04o %s:%s", r.Mode, owner, group) {
				return r, errors.New("action.owner")
			}
			r.Target = r.Mode & 0640
		}
		if r.Mode == r.Target {
			return r, errors.New("action.changed")
		}
	}
	return r, nil
}

// O_NOFOLLOW 覆盖每个父目录，目录描述符固定后才做无覆盖重命名。
func pinnedParent(name string) (int, error) {
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return -1, errors.New("action.source")
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Dir(name), "/"), "/") {
		if part == "" {
			continue
		}
		next, e := unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return -1, e
		}
		fd = next
	}
	return fd, nil
}
func openEvidence(name string) (*os.File, *unix.Stat_t, error) {
	fd, err := pinnedParent(name)
	if err != nil {
		return nil, nil, err
	}
	defer unix.Close(fd)
	n, err := unix.Openat(fd, filepath.Base(name), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var st unix.Stat_t
	if unix.Fstat(n, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07000 != 0 || st.Nlink != 1 || st.Size > maxScriptSize {
		unix.Close(n)
		return nil, nil, errors.New("action.source")
	}
	return os.NewFile(uintptr(n), name), &st, nil
}
func moveEvidence(src, dst string) error {
	from, err := pinnedParent(src)
	if err != nil {
		return err
	}
	defer unix.Close(from)
	to, err := pinnedParent(dst)
	if err != nil {
		return err
	}
	defer unix.Close(to)
	return unix.Renameat2(from, filepath.Base(src), to, filepath.Base(dst), unix.RENAME_NOREPLACE)
}
func (r recovery) verify(name string, mode uint32) (*os.File, error) {
	file, st, err := openEvidence(name)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(file, maxScriptSize+1))
	if err != nil || contentDigest(b) != r.Digest || st.Mode&0777 != mode || st.Ino != r.Inode || uint64(st.Dev) != r.Device || st.Uid != r.Owner || st.Gid != r.Group {
		file.Close()
		return nil, errors.New("action.changed")
	}
	return file, nil
}
func applyRecovery(dir string, r recovery, restore bool) error {
	meta := filepath.Join(dir, r.ID+".json")
	from, to := r.Source, r.Source
	before, after := r.Mode, r.Target
	if r.Kind == "quarantine" {
		to = filepath.Join(dir, r.ID+".isolated")
		after = r.Mode
	}
	if restore {
		from, to = to, from
		before, after = after, before
	}
	f, err := r.verify(from, before)
	if err != nil {
		return err
	}
	defer f.Close()
	if !restore {
		if err = writeIfChanged(meta, r); err != nil {
			return err
		}
	}
	if from != to {
		err = moveEvidence(from, to)
	} else {
		err = f.Chmod(os.FileMode(after))
	}
	if err != nil {
		if !restore {
			_ = os.Remove(meta)
		}
		return err
	}
	check, err := r.verify(to, after)
	if err != nil {
		var rollback error
		if from != to {
			rollback = moveEvidence(to, from)
		} else {
			rollback = f.Chmod(os.FileMode(before))
		}
		if rollback != nil {
			return fmt.Errorf("action.rollback: %w", rollback)
		}
		if !restore {
			_ = os.Remove(meta)
		}
		return err
	}
	check.Close()
	if restore {
		return os.Remove(meta)
	}
	return nil
}
