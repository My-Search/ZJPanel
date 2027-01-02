package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/plugin/worker"
)

// 审批、解释和页面服务使用同一次读取的不可变快照，避免授权后从磁盘加载不同的内容。
type bundle struct {
	mf                        *Manifest
	digest, raw, code, source string
	assets                    map[string][]byte
	signature                 string
}

func readBundle(dir string) (*bundle, error) {
	b := &bundle{assets: map[string][]byte{}}
	src := map[string]string{}
	h := sha256.New()
	var total int64
	count := 0
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fs.ErrInvalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		count++
		if !d.Type().IsRegular() || count > maxPluginFiles {
			return fmt.Errorf("plugin file: %s", name)
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		data, err := limited(f, min(maxPluginFileBytes, maxPluginTotalSize-total))
		if err != nil {
			return err
		}
		total += int64(len(data))
		if name == "plugin.sig" {
			b.signature = strings.TrimSpace(string(data))
			if b.signature == "" {
				return errors.New("empty plugin.sig")
			}
			return nil
		}
		fmt.Fprintf(h, "%d:%s%d:", len(name), name, len(data))
		h.Write(data)
		switch {
		case name == "plugin.yaml":
			b.raw = string(data)
		case strings.HasPrefix(name, "dist/"):
			b.assets[strings.TrimPrefix(name, "dist/")] = data
		case !strings.Contains(name, "/") && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			src[name] = string(data)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	b.digest = hex.EncodeToString(h.Sum(nil))
	if b.mf, err = parseManifestBytes([]byte(b.raw)); err != nil {
		return nil, err
	}
	if err = b.mf.validate(); err != nil {
		return nil, err
	}
	if src["main.go"] == "" {
		return nil, errors.New("main.go")
	}
	if b.code, err = worker.Source(src); err != nil {
		return nil, err
	}
	if len(b.code) > maxIO {
		return nil, errors.New("Go source > 2 MiB")
	}
	return b, nil
}

type Preview struct {
	*Manifest
	Digest string `json:"digest"`
	Signed bool   `json:"signed"`
}

// 每次解包都使用独立的空目录，检查全部通过后才能发布到正式目录。
func stage(root string, data []byte, verify func([]byte, string) error, fn func(string, *bundle) error) error {
	if len(data) > maxGitHubZip {
		return fmt.Errorf("zip > %d", maxGitHubZip)
	}
	if root != "" {
		if err := os.MkdirAll(root, 0700); err != nil {
			return err
		}
	}
	tmp, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dir, _, err := unzipPlugin(data, tmp)
	if err != nil {
		return err
	}
	b, err := readBundle(dir)
	if err != nil {
		return err
	}
	if b.signature != "" {
		if err = verify([]byte(b.digest), b.signature); err != nil {
			return err
		}
	}
	return fn(dir, b)
}
func Inspect(data []byte) (Preview, error) { return inspect(data, verifySignature) }
func inspect(data []byte, verify func([]byte, string) error) (preview Preview, err error) {
	err = stage("", data, verify, func(_ string, b *bundle) error { preview = Preview{b.mf, b.digest, b.signature != ""}; return nil })
	return
}
func (m *Manager) InstallZip(data []byte) (string, error) { return m.InstallReviewed(data, "zip", "") }
func (m *Manager) InstallGitHub(data []byte, sourceURL ...string) (string, error) {
	return m.InstallReviewed(data, "github", "", sourceURL...)
}
func (m *Manager) InstallReviewed(data []byte, source, expected string, sourceURL ...string) (string, error) {
	m.ops.Lock()
	defer m.ops.Unlock()
	var id string
	err := stage(m.extRoot(), data, verifySignature, func(dir string, b *bundle) error {
		id = b.mf.ID
		if expected != "" && expected != b.digest {
			return errors.New("plugin.digest_mismatch")
		}
		if m.isBuiltin(id) {
			return fmt.Errorf("builtin: %s", id)
		}
		final := m.extDir(id)
		if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("plugin exists: %s", id)
		}
		if err := os.Rename(dir, final); err != nil {
			return err
		}
		rec := model.PluginRecord{PluginID: id, Name: b.mf.Name, Version: b.mf.Version, InstalledAt: time.Now(), Manifest: b.raw, PackageDigest: b.digest, Source: source}
		if len(sourceURL) > 0 {
			rec.SourceURL = sourceURL[0]
		}
		if err := m.db.Create(&rec).Error; err != nil {
			return errors.Join(err, os.RemoveAll(final))
		}
		return nil
	})
	return id, err
}

// Approve 只通过已登录的管理员界面调用。空摘要表示撤销；MCP 不能代替管理员授权。
func (m *Manager) Approve(id, digest string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if !ValidID(id) || m.isBuiltin(id) {
		return fs.ErrInvalid
	}
	if digest == "" {
		if err := m.disable(id); err != nil {
			return err
		}
		return m.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&model.PluginRevision{}).Where("plugin_id = ?", id).Update("approved", false).Error; err != nil {
				return err
			}
			return tx.Model(&model.PluginRecord{}).Where("plugin_id = ?", id).Update("approved_digest", "").Error
		})
	}
	b, err := readBundle(m.extDir(id))
	if err != nil {
		return err
	}
	if b.mf.ID != id || b.digest != digest || m.current(id) != nil {
		return errors.New("plugin.digest_mismatch")
	}
	if b.signature != "" {
		if err := verifySignature([]byte(b.digest), b.signature); err != nil {
			return err
		}
	}
	var record model.PluginRecord
	err = m.db.Where("plugin_id = ?", id).First(&record).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if record.PackageDigest != "" && record.PackageDigest != digest {
		return errors.New("plugin.digest_mismatch")
	}
	record.PluginID = id
	record.Enabled = false
	record.PackageDigest = digest
	record.ApprovedDigest = digest
	record.Name = b.mf.Name
	record.Version = b.mf.Version
	record.Manifest = b.raw
	if err := m.db.Save(&record).Error; err != nil {
		return err
	}
	m.cancelRecovery(id)
	return nil
}

func (m *Manager) Uninstall(id string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if !ValidID(id) || m.isBuiltin(id) {
		return fs.ErrInvalid
	}
	if err := m.checkDependents(id, ""); err != nil {
		return err
	}
	if rt := m.current(id); rt != nil {
		if err := m.release(rt); err != nil {
			return err
		}
	}
	if err := m.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("plugin_id = ?", id).Delete(&model.PluginSetting{}).Error; err != nil {
			return err
		}
		for _, row := range []any{&model.PluginRevision{}, &model.PluginDiagnostic{}, &model.PluginRecord{}} {
			if err := tx.Where("plugin_id = ?", id).Delete(row).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	m.cancelRecovery(id)
	m.mu.Lock()
	delete(m.logs, id)
	m.mu.Unlock()
	return errors.Join(os.RemoveAll(m.extDir(id)), os.RemoveAll(m.historyDir(id)))
}

// 数据库中提交的摘要是升级提交点。中途断电时，先还原目录再加载插件。
func (m *Manager) recoverPackages() {
	entries, _ := os.ReadDir(m.extRoot())
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), ".rollback-")
		if !ok || !ValidID(id) || !e.IsDir() {
			continue
		}
		var rec model.PluginRecord
		if m.db.Where("plugin_id = ?", id).First(&rec).Error != nil {
			continue
		}
		final, backup := m.extDir(id), m.extDir(e.Name())
		if b, err := readBundle(final); err == nil && b.digest == rec.PackageDigest {
			_ = os.RemoveAll(backup)
			continue
		}
		// 中断时不能用损坏的临时目录覆盖仍可人工恢复的正式目录。
		b, err := readBundle(backup)
		if err != nil || b.mf.ID != id || rec.PackageDigest != "" && b.digest != rec.PackageDigest {
			m.logFor(id).add("recovery: backup digest mismatch")
			continue
		}
		if err = os.RemoveAll(final); err == nil {
			err = os.Rename(backup, final)
		}
		if err != nil {
			m.logFor(id).add("recovery: " + err.Error())
		}
	}
}
