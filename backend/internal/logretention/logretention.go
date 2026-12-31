// Package logretention 统一 WAF 日志保留天数：设置页读写同一份配置，
// 实时防护事件与访问日志命中清理都从这里读取，避免多处各自硬编码。
package logretention

import (
	"strconv"
	"strings"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

const (
	SettingKey  = "logs.retention_days"
	DefaultDays = 7
	MinDays     = 1
	MaxDays     = 365
)

func Valid(days int) bool { return days >= MinDays && days <= MaxDays }

// Days 读取当前日志保留天数；未配置或数据非法时回落到默认 7 天。
func Days(db *gorm.DB) int {
	if db == nil {
		return DefaultDays
	}
	var rec model.Setting
	if err := db.Where("key = ?", SettingKey).First(&rec).Error; err != nil {
		return DefaultDays
	}
	days, err := strconv.Atoi(strings.TrimSpace(rec.Value))
	if err != nil || !Valid(days) {
		return DefaultDays
	}
	return days
}
