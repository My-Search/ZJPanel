package plugin

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	sdk "zjpanel/backend/sdk/plugin"
)

const PasswordMask = "********"

type settingValues map[string]model.PluginSetting

func saveValues(tx *gorm.DB, values settingValues) error {
	for _, row := range values {
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "plugin_id"}, {Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value", "kind", "encrypted"})}).Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

func settingDef(defs []sdk.SettingDef, key string) sdk.SettingDef {
	for _, def := range defs {
		if def.Key == key {
			return def
		}
	}
	// SDK 允许插件保存未在设置页声明的私有键。
	return sdk.SettingDef{Key: key, Type: "text"}
}

func (m *Manager) encode(id string, d sdk.SettingDef, v string) (model.PluginSetting, error) {
	row := model.PluginSetting{PluginID: id, Key: d.Key, Value: v, Kind: d.Type}
	if v != "" {
		switch d.Type {
		case "password":
			if m.box == nil {
				return row, errors.New("plugin SecretBox unavailable")
			}
			enc, err := m.box.SealECtx(pkg.CtxPluginSetting(id, d.Key), v)
			if err != nil {
				return row, err
			}
			row.Value, row.Encrypted = enc, true
		case "select":
			if !slices.Contains(d.Options, v) {
				return row, fmt.Errorf("select: %s", d.Key)
			}
		case "switch":
			if v != "true" && v != "false" {
				return row, fmt.Errorf("switch: %s", d.Key)
			}
		}
	}
	return row, nil
}

// 只有旧数据没有 Kind。已声明的密码按历史格式处理；被移除的密码仍可用原键认证识别。
// 非密码文本不能仅因前缀长得像密文而被改写。条件更新避免覆盖并发保存的新值。
func (m *Manager) classify(row *model.PluginSetting, def sdk.SettingDef) error {
	if row.Kind != "" {
		return nil
	}
	old := row.Value
	row.Kind = def.Type
	if old != "" && strings.HasPrefix(old, "v2:") {
		if def.Type == "password" {
			row.Encrypted = true
		} else if m.box != nil {
			if _, err := m.box.OpenCtx(pkg.CtxPluginSetting(row.PluginID, row.Key), old); err == nil {
				row.Kind, row.Encrypted = "password", true
			}
		}
	}
	if old != "" && row.Kind == "password" && !row.Encrypted {
		sealed, err := m.encode(row.PluginID, def, old)
		if err != nil {
			return err
		}
		*row = sealed
	}
	return m.db.Model(&model.PluginSetting{}).Where("plugin_id = ? AND key = ? AND value = ? AND (kind IS NULL OR kind = '')", row.PluginID, row.Key, old).
		Updates(map[string]any{"kind": row.Kind, "encrypted": row.Encrypted, "value": row.Value}).Error
}

func (m *Manager) storedSettings(mf *Manifest) (settingValues, error) {
	var rows []model.PluginSetting
	if err := m.db.Where("plugin_id = ?", mf.ID).Find(&rows).Error; err != nil {
		return nil, err
	}
	values := make(settingValues, len(rows))
	for _, row := range rows {
		if err := m.classify(&row, settingDef(mf.Settings, row.Key)); err != nil {
			return nil, err
		}
		values[row.Key] = row
	}
	return values, nil
}

// SettingView 不把密文或解密结果交给面板/MCP。
func (m *Manager) SettingView(id string, def sdk.SettingDef) (string, error) {
	var row model.PluginSetting
	err := m.db.Where("plugin_id = ? AND key = ?", id, def.Key).First(&row).Error
	if err != nil {
		return "", err
	}
	if err = m.classify(&row, def); err != nil {
		return "", err
	}
	if row.Value != "" && (def.Type == "password" || row.Kind == "password" || row.Encrypted) {
		return PasswordMask, nil
	}
	return row.Value, nil
}

func (c *ctxImpl) SettingGet(k string) (string, error) {
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	row, ok := c.pending[k]
	if !ok {
		if c.replaceSettings {
			return "", gorm.ErrRecordNotFound
		}
		if err := c.mgr.db.Where("plugin_id = ? AND key = ?", c.id, k).First(&row).Error; err != nil {
			return "", err
		}
		if err := c.mgr.classify(&row, settingDef(c.rt.manifest.Settings, k)); err != nil {
			return "", err
		}
	}
	return c.mgr.decode(row)
}

func (m *Manager) decode(row model.PluginSetting) (string, error) {
	if !row.Encrypted {
		return row.Value, nil
	}
	if m.box == nil {
		return "", errors.New("plugin SecretBox unavailable")
	}
	return m.box.OpenCtx(pkg.CtxPluginSetting(row.PluginID, row.Key), row.Value)
}

func (c *ctxImpl) SettingSet(k, v string) error {
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	if c.rt.lifetime.Err() != nil {
		return errors.New("plugin stopped")
	}
	row, err := c.mgr.encode(c.id, settingDef(c.rt.manifest.Settings, k), v)
	if err != nil {
		return err
	}
	if c.pending != nil {
		c.pending[k] = row
		return nil
	}
	return saveValues(c.mgr.db, settingValues{k: row})
}

// SaveSettings 面板和 MCP 共用。对停用插件只存值；对运行实例先以候选值重新初始化。
func (m *Manager) SaveSettings(id string, values map[string]string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if !ValidID(id) {
		return fmt.Errorf("plugin id: %s", id)
	}
	var defs []sdk.SettingDef
	if ctor, ok := m.builtins[id]; ok {
		defs = ctor().Meta().Settings
	} else {
		b, err := readBundle(m.extDir(id))
		if err != nil {
			return err
		}
		var record model.PluginRecord
		if err := m.db.Where("plugin_id = ?", id).First(&record).Error; err != nil {
			return err
		}
		if b.mf.ID != id || record.PackageDigest != "" && record.PackageDigest != b.digest {
			return errors.New("plugin id mismatch")
		}
		defs = b.mf.Settings
	}
	pending := settingValues{}
	for k, v := range values {
		i := slices.IndexFunc(defs, func(d sdk.SettingDef) bool { return d.Key == k })
		if i < 0 {
			return fmt.Errorf("settings: %q", k)
		}
		d := defs[i]
		if d.Type == "password" && v == PasswordMask {
			continue
		}
		encoded, err := m.encode(id, d, v)
		if err != nil {
			return err
		}
		pending[k] = encoded
	}
	if len(pending) == 0 {
		return nil
	}
	old := m.current(id)
	if old == nil {
		return m.db.Transaction(func(tx *gorm.DB) error { return saveValues(tx, pending) })
	}
	if err := m.releaseFor(old, false); err != nil {
		return err
	}
	if err := m.start(id, nil, pending); err != nil {
		if recovery := m.start(id, nil, nil); recovery != nil {
			m.blockDependents(id)
			return fmt.Errorf("%w; rollback: %w", err, recovery)
		}
		return err
	}
	return nil
}

// 升级以完整设置快照为输入；初始化只能看到候选版本的键，不可读到已重命名的旧键。
func (m *Manager) migrateSettings(mf *Manifest, stored settingValues) (settingValues, error) {
	values := make(settingValues, len(stored))
	for k, row := range stored {
		values[k] = row
	}
	for _, d := range mf.Settings {
		old := d.Key
		if from, rename := mf.RenameSettings[d.Key]; rename {
			if _, exists := stored[from]; exists {
				if _, conflict := stored[d.Key]; conflict {
					return nil, fmt.Errorf("renameSettings: %s already exists", d.Key)
				}
				old = from
			}
		}
		row, ok := stored[old]
		if !ok {
			continue
		}
		if (row.Encrypted || row.Kind == "password") && d.Type != "password" {
			return nil, fmt.Errorf("settings: %s must remain password", d.Key)
		}
		if old == d.Key && row.Kind == d.Type {
			continue
		}
		plain, err := m.decode(row)
		if err != nil {
			return nil, err
		}
		delete(values, old)
		values[d.Key], err = m.encode(mf.ID, d, plain)
		if err != nil {
			return nil, err
		}
	}
	return values, nil
}
