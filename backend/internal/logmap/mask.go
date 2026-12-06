package logmap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// 请求地图「展示屏蔽」规则：只影响地图展示与统计口径，不拦截、不丢弃任何请求。
// 命中规则（国家或经纬度矩形）的请求不进常规聚合（国家/城市/站点/状态码/最近请求），
// 但仍在实时流中推送并标记 Masked，前端以红色流线区分——表示「来自屏蔽区域」。
//
// 与安全中心「按国家封禁」是两回事：封禁在 nginx 层 444/403 真正拦截，请求根本不进日志；
// 这里的屏蔽只是面板显示层的取舍，请求照常被 nginx 处理。

// MaskRect 经纬度矩形（西/东经、南/北纬，闭区间）。
type MaskRect struct {
	West  float64 `json:"west"`
	East  float64 `json:"east"`
	South float64 `json:"south"`
	North float64 `json:"north"`
}

// MaskRule 屏蔽规则：国家码集合 + 矩形集合，任一命中即屏蔽。
type MaskRule struct {
	Countries []string   `json:"countries"`
	Rects     []MaskRect `json:"rects"`
}

// Empty 无任何规则：调用方据此走「零判断」快路径。
func (m MaskRule) Empty() bool { return len(m.Countries) == 0 && len(m.Rects) == 0 }

// match 判断一条请求是否落在屏蔽区域。nil / 空规则直接返回 false（无屏蔽时零额外开销）。
func (m *MaskRule) match(e Entry) bool {
	if m == nil || m.Empty() {
		return false
	}
	for _, c := range m.Countries {
		if e.Country == c {
			return true
		}
	}
	if len(m.Rects) > 0 {
		// 0,0 视为「无坐标」（GeoIP 无记录 / 无质心回退时的占位值），不参与矩形判定，
		// 否则所有未知来源都会被一个恰好覆盖赤道本初子午线交点的矩形误伤。
		if e.Lat == 0 && e.Lon == 0 {
			return false
		}
		for _, r := range m.Rects {
			if e.Lon >= r.West && e.Lon <= r.East && e.Lat >= r.South && e.Lat <= r.North {
				return true
			}
		}
	}
	return false
}

// normalize 规范化：国家码大写去重（仅保留 2 位字母），矩形摆正边界并夹取到合法经纬度范围。
func (m *MaskRule) normalize() {
	countries := make([]string, 0, len(m.Countries))
	seen := map[string]bool{}
	for _, c := range m.Countries {
		c = strings.ToUpper(strings.TrimSpace(c))
		if len(c) != 2 || seen[c] {
			continue
		}
		seen[c] = true
		countries = append(countries, c)
	}
	m.Countries = countries
	rects := make([]MaskRect, 0, len(m.Rects))
	for _, r := range m.Rects {
		if r.West > r.East {
			r.West, r.East = r.East, r.West
		}
		if r.South > r.North {
			r.South, r.North = r.North, r.South
		}
		r.West = clampF(r.West, -180, 180)
		r.East = clampF(r.East, -180, 180)
		r.South = clampF(r.South, -90, 90)
		r.North = clampF(r.North, -90, 90)
		rects = append(rects, r)
	}
	m.Rects = rects
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (s *Service) maskPath() string {
	return filepath.Join(s.cfg.DataDir, "logmap", "mask.json")
}

// loadMask 启动时读取持久化规则（不存在/损坏时视为无屏蔽）。
func (s *Service) loadMask() {
	b, err := os.ReadFile(s.maskPath())
	if err != nil {
		return
	}
	var m MaskRule
	if json.Unmarshal(b, &m) != nil {
		return
	}
	m.normalize()
	if m.Empty() {
		return
	}
	s.maskMu.Lock()
	s.mask = &m
	s.maskMu.Unlock()
}

// Mask 返回当前规则（浅拷贝：切片不可变，SetMask 时整体替换指针）。
func (s *Service) Mask() MaskRule {
	s.maskMu.RLock()
	defer s.maskMu.RUnlock()
	if s.mask == nil {
		return MaskRule{}
	}
	return *s.mask
}

// SetMask 保存并生效屏蔽规则；空规则等同清除。
func (s *Service) SetMask(m MaskRule) error {
	m.normalize()
	path := s.maskPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	var ptr *MaskRule
	if !m.Empty() {
		ptr = &m
	}
	s.maskMu.Lock()
	s.mask = ptr
	s.maskMu.Unlock()
	return nil
}

// ClearMask 清除全部屏蔽规则。
func (s *Service) ClearMask() error { return s.SetMask(MaskRule{}) }

// maskSnapshot 取当前规则指针（不可变），供热路径循环复用，避免逐条加锁。
func (s *Service) maskSnapshot() *MaskRule {
	s.maskMu.RLock()
	m := s.mask
	s.maskMu.RUnlock()
	return m
}

// Masked 判断一条请求是否属于被屏蔽区域（SSE 写出处据此标记红色流线）。
func (s *Service) Masked(e Entry) bool { return s.maskSnapshot().match(e) }
