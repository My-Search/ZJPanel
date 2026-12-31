package site

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/nginx"
)

// ConfRevision 与 GetConf 不同：预检不会重建缺失文件，也不将不同步的 enabled 副本当作恢复点。
type ConfRevision struct {
	Content    string
	Advanced   bool
	Version    string
	Enabled    bool
	Restorable bool
}

var ErrConfChanged = errors.New("site configuration changed")

func (s *Service) ConfRevision(id uint) (ConfRevision, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var st model.Site
	if err := s.db.First(&st, id).Error; err != nil {
		return ConfRevision{}, err
	}
	return s.readRevision(st)
}
func (s *Service) readRevision(st model.Site) (ConfRevision, error) {
	var r ConfRevision
	if err := nginx.ValidateName(st.Domain); err != nil {
		return r, err
	}
	path := s.ng.AvailablePath(st.Domain)
	info, err := os.Lstat(path)
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return r, ErrConfChanged
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	enabled := s.ng.EnabledPath(st.Domain)
	link, err := os.Lstat(enabled)
	if err == nil {
		r.Enabled = true
		switch {
		case link.Mode()&os.ModeSymlink != 0:
			target, err := os.Stat(enabled)
			if err != nil || !os.SameFile(info, target) {
				return r, ErrConfChanged
			}
		case link.Mode().IsRegular() && link.Size() == int64(len(data)):
			copy, err := os.ReadFile(enabled)
			if err != nil || string(copy) != string(data) {
				return r, ErrConfChanged
			}
		default:
			return r, ErrConfChanged
		}
	} else if !os.IsNotExist(err) {
		return r, err
	}
	r.Content = string(data)
	r.Advanced = st.Advanced
	r.Restorable = nginx.EnsureSecurityInclude(r.Content, s.cfg.NginxPrefix) == r.Content
	r.Version = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d:%s:%t:%t:%t:%d:%d:%d:%s", st.ID, st.Domain, r.Advanced, r.Enabled, st.Maintenance, st.UpdatedAt.UnixNano(), info.ModTime().UnixNano(), info.Mode(), data))))
	return r, nil
}

func (s *Service) PrepareConf(content string) string {
	return nginx.EnsureSecurityInclude(strings.TrimSpace(content), s.cfg.NginxPrefix)
}

// ReplaceConf 在站点写锁内比较版本，再复用 nginx 的快照、测试重载和失败恢复事务。
// 恢复时必须一并恢复旧的高级模式标记；无法精确还原安全 include 时不做恢复。
func (s *Service) ReplaceConf(id uint, version, content string, advanced bool) (ConfRevision, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	var st model.Site
	if err := s.db.First(&st, id).Error; err != nil {
		return ConfRevision{}, err
	}
	current, err := s.readRevision(st)
	if err != nil || current.Version != version || nginx.EnsureSecurityInclude(content, s.cfg.NginxPrefix) != content {
		return ConfRevision{}, ErrConfChanged
	}
	if err = s.saveConfLocked(&st, content, advanced); err != nil {
		return ConfRevision{}, err
	}
	// 使用数据库回读的版本，避免时间精度或触发器差异。
	if err = s.db.First(&st, id).Error; err != nil {
		return ConfRevision{}, err
	}
	return s.readRevision(st)
}
