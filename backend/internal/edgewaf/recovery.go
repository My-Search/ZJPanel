package edgewaf

import (
	"errors"
	"os"
	"path/filepath"

	"gorm.io/gorm"
	"zjpanel/backend/internal/nginx"
)

type generatedFiles struct{ conf, inc string }

func policyFiles(base string) generatedFiles {
	return generatedFiles{
		conf: filepath.Join(base, "conf.d", "zjp-edge.conf"),
		inc:  filepath.Join(base, "zjp-security", "edge-waf.inc"),
	}
}

func (f generatedFiles) paths() []string { return []string{f.conf, f.inc} }

// 临时文件不能匹配 Nginx 的 *.conf 或 edge-*.inc。先写全再替换，不截断已生效的文件。
func replaceConfig(path, text string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".waf-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0644); err == nil {
		_, err = tmp.WriteString(text)
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (f generatedFiles) write(conf, inc string) error {
	if err := replaceConfig(f.conf, conf); err != nil {
		return err
	}
	return replaceConfig(f.inc, inc)
}

// RecoverPending 仅在启动时运行。未提交的候选行是中断标记，不用时间戳或探针猜测是否批准。
// 容器冷启动尚无 Nginx；只重启面板时则必须重载并核对旧版本后再清掉标记。
func (m *Manager) RecoverPending() error {
	if m.cfg.WAFSocket == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var pending Revision
	err := m.db.Select("id").Where("published = ?", false).Last(&pending).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	clean := func() error {
		return m.db.Where("published = ? AND id <= ?", false, pending.ID).Delete(&Revision{}).Error
	}
	id, c, err := m.current()
	if err != nil {
		return err
	}
	if pending.ID < id {
		return clean() // 后续已有成功发布，不修改当前配置。
	}
	files := policyFiles(m.cfg.NginxPrefix)
	restore := func() error {
		if id == 0 {
			// 首次发布前没有这两个文件，server.inc 的通配 include 允许空匹配。
			for _, path := range []string{files.inc, files.conf} {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		}
		if err := c.validate(); err != nil {
			return err
		}
		conf, inc, err := render(c, id, m.cfg.WAFSocket, m.cfg.AppDir)
		if err != nil {
			return err
		}
		return files.write(conf, inc)
	}
	if m.ng == nil {
		err = restore()
	} else if !m.ng.Available() {
		return ErrOffline
	} else {
		_, err = m.ng.ApplyProbedConfigChange(files.paths(), restore, nil, nginx.Probe(m.cfg.WAFSocket+".probe"), uint64(id))
	}
	if err != nil {
		return err
	}
	return clean()
}
