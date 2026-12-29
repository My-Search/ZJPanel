package backup

import (
	"os"
	"path/filepath"
	"strings"
)

// ComposeRoot 和 DataDir 可能是同一宿主机目录树的两个挂载入口。
// 不能只比较路径前缀，也不能按名称排除所有应用自己的 data/backups。
type composeScope struct {
	root      string
	deploy    string
	data      os.FileInfo
	protected []os.FileInfo
}

func (s *Service) composeScope() (*composeScope, error) {
	c := &composeScope{root: filepath.Clean(s.cfg.ComposeRoot), deploy: s.cfg.DeployDir}
	for _, dir := range []string{s.cfg.DataDir, s.backupsDir, c.deploy} {
		if dir == "" {
			continue
		}
		info, err := os.Stat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if dir == s.cfg.DataDir {
			c.data = info
		}
		c.protected = append(c.protected, info)
	}
	return c, nil
}

func (c *composeScope) excluded(dir string, info os.FileInfo) (bool, error) {
	if c.deploy != "" && filepath.Clean(c.deploy) == dir {
		return true, nil
	}
	if info != nil {
		for _, p := range c.protected {
			if os.SameFile(info, p) {
				return true, nil
			}
		}
	}
	// 未指定部署目录时，官方部署的 ./data 与 /data 是同一个目录。
	if c.data != nil && filepath.Dir(dir) == c.root {
		data, err := os.Stat(filepath.Join(dir, "data"))
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if err == nil && os.SameFile(c.data, data) {
			return true, nil
		}
	}
	return false, nil
}

// 旧版归档也执行与收集相同的目录判断。只从应用根向下查，开发环境
// ComposeRoot 本身可能位于 DataDir 下。归档不收录链接，恢复也不穿过链接。
func (c *composeScope) skipRestore(dest string) (bool, error) {
	rel, err := filepath.Rel(c.root, dest)
	if err != nil {
		return false, err
	}
	dir := c.root
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if info != nil && info.Mode()&os.ModeSymlink != 0 {
			return true, nil
		}
		if i < len(parts)-1 || info != nil && info.IsDir() {
			if skip, err := c.excluded(dir, info); skip || err != nil {
				return skip, err
			}
		}
	}
	return false, nil
}
