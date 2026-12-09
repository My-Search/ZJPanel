package boot

import (
	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

// applyLocalePreference 在服务启动前灌入持久化语言偏好：
//   - manual：设 forced 值，后台任务固定使用该语言（不受任何请求语言影响）；
//   - auto：清除 forced，并把上次访问语言灌入 LastSeen，保证首个请求前也有正确兜底。
func applyLocalePreference(db *gorm.DB) {
	var rec model.Setting
	if err := db.Where("key = ?", i18n.PreferenceSettingKey).First(&rec).Error; err != nil {
		return // 首次运行尚无偏好：显示与后台任务都按默认英文，首次登录后由前端落种子
	}
	pref, ok := i18n.ParsePreference(rec.Value)
	if !ok {
		return
	}
	if pref.Mode == i18n.ModeManual {
		i18n.SetForced(pref.Locale)
	} else {
		i18n.ClearForced()
	}
	i18n.SetLastSeen(pref.Locale)
}