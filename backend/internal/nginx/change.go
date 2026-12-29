package nginx

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// 站点状态既可能是链接，也可能是文件副本；空文件与不存在也必须区分。
type configFile struct {
	path    string
	mode    os.FileMode
	data    []byte
	link    string
	missing bool
}

func snapshotConfig(paths []string) ([]configFile, error) {
	var files []configFile
	seen := make(map[string]bool)
	for len(paths) > 0 {
		path := paths[0]
		paths = paths[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		f := configFile{path: path}
		info, err := os.Lstat(path)
		switch {
		case os.IsNotExist(err):
			f.missing = true
		case err != nil:
			return nil, err
		case info.Mode()&os.ModeSymlink != 0:
			f.link, err = os.Readlink(path)
			if err != nil {
				return nil, err
			}
			// 写文件会跟随链接，切换启用状态则会删除链接本身，两者都要能还原。
			target := f.link
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(path), target)
			}
			paths = append(paths, target)
		case info.Mode().IsRegular():
			f.mode = info.Mode().Perm()
			f.data, err = os.ReadFile(path)
			if err != nil {
				return nil, err
			}
		default:
			return nil, &os.PathError{Op: "snapshot", Path: path, Err: os.ErrInvalid}
		}
		files = append(files, f)
	}
	return files, nil
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (f configFile) restore() error {
	if f.missing {
		return removeIfPresent(f.path)
	}
	if f.link != "" {
		if link, err := os.Readlink(f.path); err == nil && link == f.link {
			return nil
		}
		if err := removeIfPresent(f.path); err != nil {
			return err
		}
		return os.Symlink(f.link, f.path)
	}
	if st, err := os.Lstat(f.path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(f.path); err != nil {
			return err
		}
	} else if current, err := os.ReadFile(f.path); err == nil && bytes.Equal(current, f.data) {
		return nil
	}
	return os.WriteFile(f.path, f.data, f.mode)
}

// ApplyConfigChange 序列化落盘、测试、重载与回滚，避免并发 reload 读到半套配置。
// commit 只在重载成功后执行，避免在等待 nginx 时长期占用 SQLite 写锁。
// commit 自身须为原子操作；提交失败时除恢复磁盘外，还要让 nginx 重新加载原配置。
func (s *Service) ApplyConfigChange(paths []string, write, commit func() error) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, err := snapshotConfig(paths)
	if err != nil {
		return "", err
	}
	out := ""
	err = write()
	if err == nil {
		out, err = s.reloadLocked()
	}
	reloaded := err == nil
	if reloaded && commit != nil {
		err = commit()
	}
	if err == nil {
		return out, nil
	}

	var rollbackErr error
	for _, f := range files {
		rollbackErr = errors.Join(rollbackErr, f.restore())
	}
	if reloaded && rollbackErr == nil {
		_, rollbackErr = s.reloadLocked()
	}
	if rollbackErr != nil {
		return out, errors.Join(err, fmt.Errorf("rollback: %w", rollbackErr))
	}
	return out, err
}
