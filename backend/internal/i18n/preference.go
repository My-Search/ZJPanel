package i18n

import (
	"encoding/json"
	"strings"
)

// 界面语言偏好的两种模式：
//   - manual：固定使用指定语言（默认）。首次访问且尚无偏好时，由前端用当时的
//     浏览器语言写入一次，之后访问不再自动覆盖；
//   - auto：每次打开面板由前端把浏览器协商语言写回，后台任务沿用最近一次访问语言。
const (
	ModeManual = "manual"
	ModeAuto   = "auto"
)

// PreferenceSettingKey 是 Setting 表中保存语言偏好的键（JSON 见 Preference）。
const PreferenceSettingKey = "ui.locale"

// Preference 语言偏好，持久化在 Setting 表 ui.locale 键（JSON 字符串）。
type Preference struct {
	Mode   string `json:"mode"`
	Locale Locale `json:"locale"`
}

// NormalizeMode 把外部传入的模式归一到 manual/auto；无法识别时按 manual（默认）。
func NormalizeMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), ModeAuto) {
		return ModeAuto
	}
	return ModeManual
}

// ParsePreference 解析 Setting 原始值。第二个返回值为 false 表示尚未初始化
// （无记录、JSON 损坏或语言值不受支持），此时 Mode 仍回退 manual。
func ParsePreference(raw string) (Preference, bool) {
	fallback := Preference{Mode: ModeManual}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, false
	}
	var p Preference
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return fallback, false
	}
	p.Mode = NormalizeMode(p.Mode)
	p.Locale = Normalize(string(p.Locale))
	if p.Locale == "" {
		return fallback, false
	}
	return p, true
}

// MarshalPreference 生成可直接写入 Setting 的 JSON。
func MarshalPreference(mode string, loc Locale) string {
	b, _ := json.Marshal(Preference{Mode: NormalizeMode(mode), Locale: loc})
	return string(b)
}