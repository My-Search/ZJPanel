package backup

import (
	"encoding/json"
	"log/slog"

	"zjpanel/backend/internal/model"
)

// 手动备份范围（设置页「备份范围」卡片勾选项）单独持久化到 Setting，
// 与定时备份的 ScheduleConfig.Items 互不影响；页面刷新/重开浏览器后仍保留上次勾选。
const settingScopeKey = "backup.scope"

// ScopeConfig 手动备份勾选范围。Items 允许为空数组（用户取消全部勾选），
// 与「从未保存过」区分：未保存过默认全选。
type ScopeConfig struct {
	Items []string `json:"items"`
}

// filterScopeItems 仅保留合法备份项并按 AllItems 的固定顺序输出（去重）；
// 与 NormalizeItems 不同，不把空列表回退为全选，以便如实保存用户取消全部勾选的状态。
func filterScopeItems(items []string) []string {
	seen := map[string]bool{}
	for _, it := range items {
		seen[it] = true
	}
	out := make([]string, 0, len(AllItems))
	for _, it := range AllItems {
		if seen[it] {
			out = append(out, it)
		}
	}
	return out
}

// loadScope 读取已保存的手动备份范围；返回第二值表示是否曾保存过。
// 从未保存或数据损坏时返回全部备份项。
func (s *Service) loadScope() ([]string, bool) {
	all := append([]string(nil), AllItems...)
	if s.db == nil {
		return all, false
	}
	var v model.Setting
	if err := s.db.Where("key = ?", settingScopeKey).First(&v).Error; err != nil {
		return all, false
	}
	var sc ScopeConfig
	if json.Unmarshal([]byte(v.Value), &sc) != nil {
		return all, false
	}
	return filterScopeItems(sc.Items), true
}

// ScopeView 当前手动备份范围（首次使用默认全选）。
func (s *Service) ScopeView() *ScopeConfig {
	items, _ := s.loadScope()
	return &ScopeConfig{Items: items}
}

// SaveScope 校验并保存手动备份范围；未知项剔除，显式空数组原样保存。
func (s *Service) SaveScope(sc ScopeConfig) (*ScopeConfig, error) {
	sc.Items = filterScopeItems(sc.Items)
	b, err := json.Marshal(sc)
	if err != nil {
		return nil, err
	}
	if err := s.db.Save(&model.Setting{Key: settingScopeKey, Value: string(b)}).Error; err != nil {
		return nil, err
	}
	slog.Info("手动备份范围已保存", "items", sc.Items)
	return &ScopeConfig{Items: sc.Items}, nil
}