package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/mod/semver"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// 版本历史独立于 .rollback- 事务日志。相同摘要复用不可变文件，设置则按每次切换单独快照。
func (m *Manager) historyDir(id string) string { return m.extDir(".history-" + id) }

func (m *Manager) History(id string) ([]model.PluginRevision, error) {
	if !ValidID(id) || m.isBuiltin(id) {
		return nil, fs.ErrInvalid
	}
	rows := []model.PluginRevision{}
	err := m.db.Omit("settings").Where("plugin_id = ?", id).Order("id DESC").Find(&rows).Error
	return rows, err
}

// 先复制到新的私有目录，再重新检查完整包摘要（包括 SDK 不使用的文件）。
func (m *Manager) copyVersion(id, src, digest string) (string, *bundle, error) {
	dir, err := os.MkdirTemp(m.extRoot(), ".version-")
	if err != nil {
		return "", nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	root, err := os.OpenRoot(src)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	if err = os.CopyFS(dir, root.FS()); err != nil {
		return "", nil, err
	}
	b, err := readBundle(dir)
	if err != nil {
		return "", nil, err
	}
	if b.digest != digest || b.mf.ID != id {
		return "", nil, errors.New("plugin.digest_mismatch")
	}
	ok = true
	return dir, b, nil
}

func (m *Manager) archiveVersion(id string, b *bundle) error {
	root := m.historyDir(id)
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dest := filepath.Join(root, b.digest)
	if existing, err := readBundle(dest); err == nil && existing.digest == b.digest {
		return nil
	}
	tmp, _, err := m.copyVersion(id, m.extDir(id), b.digest)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	return os.Rename(tmp, dest)
}

type versionChange struct {
	next     *bundle
	previous model.PluginRevision
	record   model.PluginRecord
}

// 包记录、历史、待验证标记和整份设置只有一个提交点。运行升级在 OnInit 和挂载全部成功后才到这里。
func (v *versionChange) commit(tx *gorm.DB, running bool, values settingValues) error {
	if err := tx.Create(&v.previous).Error; err != nil {
		return err
	}
	r := v.record
	if running {
		r.Enabled, r.Verified = true, true
	}
	if r.Verified || v.previous.Action == "auto_rollback" {
		r.FallbackID = 0
	} else if r.FallbackID == 0 && !v.previous.Unavailable {
		// 连续停用升级时不以未经验证的中间版本覆盖原恢复点。
		r.FallbackID = v.previous.ID
	}
	if err := tx.Save(&r).Error; err != nil {
		return err
	}
	if err := tx.Where("plugin_id = ?", r.PluginID).Delete(&model.PluginSetting{}).Error; err != nil {
		return err
	}
	return saveValues(tx, values)
}

func (m *Manager) Upgrade(id string, data []byte, digest, source string, sourceURL ...string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if !ValidID(id) || m.isBuiltin(id) || m.stopped {
		return fs.ErrInvalid
	}
	return stage(m.extRoot(), data, verifySignature, func(dir string, b *bundle) error {
		if id != b.mf.ID || digest != b.digest {
			return errors.New("plugin.digest_mismatch")
		}
		var rec model.PluginRecord
		if err := m.db.Where("plugin_id = ?", id).First(&rec).Error; err != nil {
			return err
		}
		if semver.Compare(version(b.mf.Version), version(rec.Version)) <= 0 {
			return fmt.Errorf("version: %s <= %s", b.mf.Version, rec.Version)
		}
		b.source = source
		if len(sourceURL) > 0 && sourceURL[0] != "" {
			rec.SourceURL = sourceURL[0]
		}
		err := m.switchVersion(rec, dir, b, nil, "upgrade")
		if err == nil {
			m.dropCachedUpdate(id)
		}
		return err
	})
}

// Rollback 必须显式确认当前摘要、目标摘要及快照 ID；不会恢复历史资源范围或自动重启偏好。
func (m *Manager) Rollback(id string, revision uint, digest, current string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if !ValidID(id) || m.isBuiltin(id) || revision == 0 || digest == "" || current == "" || m.stopped {
		return fs.ErrInvalid
	}
	var rec model.PluginRecord
	if err := m.db.Where("plugin_id = ? AND package_digest = ?", id, current).First(&rec).Error; err != nil {
		return err
	}
	return m.restoreVersion(rec, revision, digest, false)
}

func (m *Manager) restoreVersion(rec model.PluginRecord, revision uint, digest string, automatic bool) error {
	var snap model.PluginRevision
	if err := m.db.Where("plugin_id = ? AND id = ?", rec.PluginID, revision).First(&snap).Error; err != nil {
		return err
	}
	if snap.Unavailable || !automatic && snap.Digest != digest {
		return errors.New("plugin.digest_mismatch")
	}
	if len(snap.Digest) != 64 || !ValidID(snap.Digest) {
		return fs.ErrInvalid
	}
	dir, b, err := m.copyVersion(rec.PluginID, filepath.Join(m.historyDir(rec.PluginID), snap.Digest), snap.Digest)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if b.signature != "" && !automatic {
		if err = verifySignature([]byte(b.digest), b.signature); err != nil {
			return err
		}
	}
	b.source = snap.Source
	action := "rollback"
	if automatic {
		action = "auto_rollback"
	}
	return m.switchVersion(rec, dir, b, &snap, action)
}

func (m *Manager) switchVersion(rec model.PluginRecord, dir string, b *bundle, snap *model.PluginRevision, action string) error {
	id := rec.PluginID
	if err := m.checkDependents(id, b.mf.Version); err != nil {
		return err
	}
	old := m.current(id)
	if old != nil {
		if err := m.checkDependencies(b.mf); err != nil {
			return err
		}
	}
	final, backup := m.extDir(id), m.extDir(".rollback-"+id)
	before, err := readBundle(final)
	unavailable := err != nil || before.mf.ID != id || rec.PackageDigest != "" && before.digest != rec.PackageDigest
	if unavailable {
		// 保留用管理员审核的新包或历史快照修复损坏安装的能力。不能把变动过的文件归入原摘要。
		if old != nil || action == "auto_rollback" {
			return errors.New("plugin.digest_mismatch")
		}
		mf, e := parseManifestBytes([]byte(rec.Manifest))
		if e != nil || mf.ID != id {
			return errors.New("plugin.digest_mismatch")
		}
		before = &bundle{mf: mf, digest: rec.PackageDigest}
	} else if err = m.archiveVersion(id, before); err != nil {
		return err
	}
	if old != nil {
		if err = m.release(old); err != nil {
			m.blockDependents(id)
			return err
		}
	}
	restart := func(cause error) error {
		if old != nil {
			if e := m.start(id, nil, nil); e != nil {
				m.blockDependents(id)
				return errors.Join(cause, e)
			}
		}
		return cause
	}
	stored, err := m.storedSettings(before.mf)
	if err != nil {
		return restart(err)
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return restart(err)
	}
	prev := model.PluginRevision{
		PluginID: id, Version: before.mf.Version, Digest: before.digest, Source: rec.Source,
		Verified: rec.Verified || old != nil, Unavailable: unavailable,
		Approved: rec.ApprovedDigest == before.digest, Permissions: before.mf.Permissions,
		Settings: data, Action: action, ReplacedBy: b.mf.Version,
	}
	rec.Name, rec.Version, rec.Source, rec.Manifest = b.mf.Name, b.mf.Version, b.source, b.raw
	rec.PackageDigest, rec.ApprovedDigest, rec.Verified = b.digest, b.digest, false
	var values settingValues
	if snap == nil {
		values, err = m.migrateSettings(b.mf, stored)
	} else {
		err = json.Unmarshal(snap.Settings, &values)
		for key, row := range values {
			if row.PluginID != id || row.Key != key {
				return restart(fs.ErrInvalid)
			}
		}
		rec.Verified = snap.Verified
		if action == "auto_rollback" {
			rec.Enabled = false
			if !snap.Approved {
				rec.ApprovedDigest = ""
			}
		}
	}
	if err != nil {
		return restart(err)
	}
	change := &versionChange{next: b, previous: prev, record: rec}
	if err = os.Rename(final, backup); err != nil {
		return restart(err)
	}
	if err = os.Rename(dir, final); err == nil {
		if old != nil {
			err = m.start(id, change, values)
		} else {
			err = m.db.Transaction(func(tx *gorm.DB) error { return change.commit(tx, false, values) })
		}
	}
	if err != nil {
		if e := os.RemoveAll(final); e != nil {
			m.blockDependents(id)
			return errors.Join(err, e)
		}
		if e := os.Rename(backup, final); e != nil {
			m.blockDependents(id)
			return errors.Join(err, e)
		}
		return restart(err)
	}
	if !rec.Enabled {
		m.cancelRecovery(id)
	} else if old != nil {
		// 正在运行的上游升级/回退后，原本不满足的版本约束可能已满足。
		m.resumeDependents()
		m.refreshMenus()
	}
	m.logFor(id).add(action + ": " + prev.Version + " → " + rec.Version)
	if e := os.RemoveAll(backup); e != nil {
		m.logFor(id).add("cleanup: " + e.Error())
	}
	return nil
}
