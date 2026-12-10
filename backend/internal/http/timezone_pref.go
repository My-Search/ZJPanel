package httpapi

import (
	"strings"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/paneltz"
)

// TimezonePreference 读取面板时区视图：initialized=false 表示尚无记录，由前端首次登录落种子。
// 返回值 name 仅在已保存且合法时非空（供 index.html 注入与设置页展示）。
func (s *Server) TimezonePreference() (name string, initialized bool) {
	var rec model.Setting
	if err := s.db.Where("key = ?", paneltz.SettingKey).First(&rec).Error; err != nil {
		return "", false
	}
	name = strings.TrimSpace(rec.Value)
	if name == "" || !paneltz.IsKnown(name) {
		return "", false
	}
	return name, true
}

// saveTimezonePreference 保存面板时区并即时热应用（订阅者据此重建共享 cron）。
// 值未变化时跳过写库，避免前端每次同步都写 SQLite。
func (s *Server) saveTimezonePreference(name string) error {
	var rec model.Setting
	err := s.db.Where("key = ?", paneltz.SettingKey).First(&rec).Error
	if err != nil {
		if err := s.db.Create(&model.Setting{Key: paneltz.SettingKey, Value: name}).Error; err != nil {
			return err
		}
	} else if rec.Value != name {
		if err := s.db.Model(&rec).Update("value", name).Error; err != nil {
			return err
		}
	}
	return paneltz.Set(name)
}
