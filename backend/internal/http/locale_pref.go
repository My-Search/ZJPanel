package httpapi

import (
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

// localePreferenceDTO 语言偏好视图：initialized=false 表示尚无记录，由前端首次访问落种子。
type localePreferenceDTO struct {
	Mode        string `json:"mode"`
	Locale      string `json:"locale,omitempty"`
	Initialized bool   `json:"initialized"`
}

// LocalePreference 读 Setting 中的语言偏好（index.html 注入与设置页共用）。
func (s *Server) LocalePreference() localePreferenceDTO {
	var rec model.Setting
	if err := s.db.Where("key = ?", i18n.PreferenceSettingKey).First(&rec).Error; err != nil {
		return localePreferenceDTO{Mode: i18n.ModeManual}
	}
	pref, ok := i18n.ParsePreference(rec.Value)
	if !ok {
		return localePreferenceDTO{Mode: i18n.ModeManual}
	}
	return localePreferenceDTO{Mode: pref.Mode, Locale: string(pref.Locale), Initialized: true}
}

// saveLocalePreference 保存语言偏好并即时热应用：manual 设 forced 值（后台任务固定语言），
// auto 清除 forced 并记录当前语言。值未变化时跳过写库，避免自动模式每次打开面板都写 SQLite。
func (s *Server) saveLocalePreference(mode string, loc i18n.Locale) error {
	mode = i18n.NormalizeMode(mode)
	value := i18n.MarshalPreference(mode, loc)

	var rec model.Setting
	err := s.db.Where("key = ?", i18n.PreferenceSettingKey).First(&rec).Error
	if err != nil {
		if err := s.db.Create(&model.Setting{Key: i18n.PreferenceSettingKey, Value: value}).Error; err != nil {
			return err
		}
	} else if rec.Value != value {
		if err := s.db.Model(&rec).Update("value", value).Error; err != nil {
			return err
		}
	}

	if mode == i18n.ModeManual {
		i18n.SetForced(loc)
	} else {
		i18n.ClearForced()
	}
	i18n.SetLastSeen(loc)
	return nil
}
