package boot

import (
	"log/slog"
	"strings"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/paneltz"
)

// applyTimezonePreference 在服务启动前恢复面板时区，保证 cron 装配即按用户时区解释表达式。
// 尚未设置（首次运行/升级后首次启动）时保持进程本地时区，首次登录后由前端按浏览器时区落种子。
func applyTimezonePreference(db *gorm.DB) {
	var rec model.Setting
	if err := db.Where("key = ?", paneltz.SettingKey).First(&rec).Error; err != nil {
		return
	}
	tz := strings.TrimSpace(rec.Value)
	if tz == "" {
		return
	}
	if err := paneltz.Set(tz); err != nil {
		// 时区名损坏（例如手工改库）不阻断启动：沿用服务器本地时区，设置页可重新选择。
		slog.Warn("面板时区无效，沿用服务器本地时区", "timezone", tz, "err", err)
	}
}
