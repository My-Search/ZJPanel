package logmap

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 请求地图「展示屏蔽」规则：只影响地图展示与统计口径，不拦截、不丢弃任何请求。
//
// 三种模式，两套规则各自独立维护（切换模式不丢数据）：
//   - off（不使用）：保留两套规则但不生效，地图统计显示全部请求
//   - block（屏蔽模式）：命中规则的国家/矩形/多边形 = 不显示（黑名单）
//   - allow（开放模式）：命中规则 = 允许，其余 = 不显示（白名单）
//
// 与安全中心「按国家封禁」是两回事：封禁在 nginx 层 444/403 真正拦截，请求根本不进日志；
// 这里的屏蔽只是面板显示层的取舍，请求照常被 nginx 处理。

const (
	MaskModeOff   = "off"   // 不使用：规则保留但不参与过滤
	MaskModeBlock = "block" // 黑名单：命中即屏蔽
	MaskModeAllow = "allow" // 白名单：命中即放行，其余屏蔽
)

// MaskPoint 多边形顶点（经纬度）。
type MaskPoint struct {
	Lon float64 `json:"lon"`
	Lat float64 `json:"lat"`
}

// MaskRect 经纬度矩形（西/东经、南/北纬，闭区间）。
type MaskRect struct {
	West  float64 `json:"west"`
	East  float64 `json:"east"`
	South float64 `json:"south"`
	North float64 `json:"north"`
}

// MaskRule 一套图形规则：国家码集合 + 矩形集合 + 多边形集合，任一命中即视为命中。
type MaskRule struct {
	Countries []string      `json:"countries"`
	Rects     []MaskRect    `json:"rects"`
	Polygons  [][]MaskPoint `json:"polygons"`

	// EnforceCountries 真实拦截时使用的国家码集合（由前端按 world.json 国界与图形求交后给出）。
	// GeoIP 只有国家级精度：矩形/多边形无法精确到任意形状，前端算出「与图形相交的国家」写在这里，
	// 拦截按这些国家精确下发，而不是只靠质心近似。仅参与拦截，不影响地图展示。
	EnforceCountries []string `json:"enforceCountries,omitempty"`
}

// Empty 无任何规则：调用方据此走「零判断」快路径。
func (m MaskRule) Empty() bool {
	return len(m.Countries) == 0 && len(m.Rects) == 0 && len(m.Polygons) == 0
}

// enforceEmpty 拦截维度是否为空（EnforceCountries 只参与拦截，不参与展示判定）。
func (m MaskRule) enforceEmpty() bool {
	return m.Empty() && len(m.EnforceCountries) == 0
}

// MaskConfig 完整配置：模式 + 两套独立规则（off 时规则保留但不生效）。
type MaskConfig struct {
	Mode  string   `json:"mode"`  // off / block / allow
	Block MaskRule `json:"block"` // 屏蔽模式的规则
	Allow MaskRule `json:"allow"` // 开放模式的规则

	// Enforce 真实拦截：把国家规则同步到安全中心 nginx geo（命中返回 444/403）。
	// 矩形/多边形按国家质心近似转换为国家；仅影响面板展示的旧行为保持不变（默认 false）。
	Enforce bool `json:"enforce"`
}

// Active 当前生效的规则（off 模式没有生效规则）。
func (c *MaskConfig) Active() MaskRule {
	if c == nil || c.Mode == MaskModeOff {
		return MaskRule{}
	}
	if c.Mode == MaskModeAllow {
		return c.Allow
	}
	return c.Block
}

// masked 判断一条请求是否「不显示」（被屏蔽）。
//   - off：不屏蔽任何请求（规则保留但不生效）
//   - block：命中规则 → 屏蔽
//   - allow：未命中规则 → 屏蔽；白名单为空视为未启用（不屏蔽任何请求，避免误伤全站）
func (c *MaskConfig) masked(e Entry) bool {
	if c == nil || c.Mode == MaskModeOff {
		return false
	}
	if c.Mode == MaskModeAllow {
		if c.Allow.Empty() {
			return false // 白名单为空 = 不启用
		}
		return !c.Allow.match(e)
	}
	return c.Block.match(e)
}

// Empty 两套规则都没配任何规则（与当前模式无关）。
// EnforceCountries 不单独构成「已配置」：它是展示规则的派生拦截集合，
// 前端画区域时展示规则同时存在，两者不会只有其一的正常情况。
// 但为防误清（例如前端只提交了 enforceCountries），这里把它也算作有效配置。
func (c *MaskConfig) Empty() bool {
	return c == nil || (c.Block.enforceEmpty() && c.Allow.enforceEmpty())
}

// match 判断请求是否落在规则范围内。
func (m *MaskRule) match(e Entry) bool {
	if m == nil || m.Empty() {
		return false
	}
	for _, c := range m.Countries {
		if e.Country == c {
			return true
		}
	}
	// 0,0 视为「无坐标」（GeoIP 无记录 / 无质心回退时的占位值），不参与矩形/多边形判定，
	// 否则所有未知来源都会被恰好覆盖赤道本初子午线交点的图形误伤。
	if e.Lat == 0 && e.Lon == 0 {
		return false
	}
	for _, r := range m.Rects {
		if e.Lon >= r.West && e.Lon <= r.East && e.Lat >= r.South && e.Lat <= r.North {
			return true
		}
	}
	for _, p := range m.Polygons {
		if pointInPolygon(e.Lon, e.Lat, p) {
			return true
		}
	}
	return false
}

// pointInPolygon 射线法判断点是否在多边形内（支持任意凸/凹多边形，顶点顺序不限）。
func pointInPolygon(lon, lat float64, poly []MaskPoint) bool {
	n := len(poly)
	if n < 3 {
		return false
	}
	inside := false
	for i, j := 0, n-1; i < n; j, i = i, i+1 {
		pi, pj := poly[i], poly[j]
		// 顶点重合视为命中
		if pi.Lon == lon && pi.Lat == lat {
			return true
		}
		if (pi.Lat > lat) != (pj.Lat > lat) {
			// 求交点经度：x = (lat - pj.lat) * (pi.lon - pj.lon) / (pi.lat - pj.lat) + pj.lon
			x := (lat-pj.Lat)*(pi.Lon-pj.Lon)/(pi.Lat-pj.Lat) + pj.Lon
			if lon < x {
				inside = !inside
			}
		}
	}
	return inside
}

// normalize 规范化：国家码大写去重（仅保留 2 位字母）；矩形摆正边界并夹取；
// 多边形去重相邻重复点、不足 3 个顶点的丢弃、经纬度夹取。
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
	enforce := make([]string, 0, len(m.EnforceCountries))
	seenEnforce := map[string]bool{}
	for _, c := range m.EnforceCountries {
		c = strings.ToUpper(strings.TrimSpace(c))
		if len(c) != 2 || seenEnforce[c] {
			continue
		}
		seenEnforce[c] = true
		enforce = append(enforce, c)
	}
	m.EnforceCountries = enforce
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
	polys := make([][]MaskPoint, 0, len(m.Polygons))
	for _, p := range m.Polygons {
		clean := make([]MaskPoint, 0, len(p))
		for _, pt := range p {
			pt.Lon = clampF(pt.Lon, -180, 180)
			pt.Lat = clampF(pt.Lat, -90, 90)
			if len(clean) > 0 {
				last := clean[len(clean)-1]
				if math.Abs(last.Lon-pt.Lon) < 1e-9 && math.Abs(last.Lat-pt.Lat) < 1e-9 {
					continue // 相邻重复点
				}
			}
			clean = append(clean, pt)
		}
		// 首尾重复点去掉
		if len(clean) > 1 {
			first, last := clean[0], clean[len(clean)-1]
			if math.Abs(first.Lon-last.Lon) < 1e-9 && math.Abs(first.Lat-last.Lat) < 1e-9 {
				clean = clean[:len(clean)-1]
			}
		}
		if len(clean) >= 3 {
			polys = append(polys, clean)
		}
	}
	m.Polygons = polys
}

// normalize 规范化整个配置：非法/缺失模式兜底为 block（旧客户端只传规则），
// off/allow 原样保留；两套规则各自规范化。
func (c *MaskConfig) normalize() {
	if c.Mode != MaskModeOff && c.Mode != MaskModeAllow {
		c.Mode = MaskModeBlock
	}
	if c.Mode == MaskModeOff {
		c.Enforce = false // off 时不拦截；规则保留，重新启用模式后需再次开启拦截
	}
	c.Block.normalize()
	c.Allow.normalize()
}

// EnforcedCountries 返回真实拦截需要下发的国家码。
// 优先用前端按国界求交得到的 EnforceCountries（精确）；缺失时退回：
// country 规则直接使用 + 矩形/多边形按国家质心近似（GeoIP Country 库没有请求级坐标，
// 无法在 nginx 精确到任意图形）。返回排序去重后的 ISO 代码。
func (c MaskConfig) EnforcedCountries() []string {
	if c.Mode == MaskModeOff {
		return nil
	}
	rule := c.Active()
	if rule.enforceEmpty() {
		return nil
	}
	seen := map[string]bool{}
	for _, code := range rule.Countries {
		if code != "" {
			seen[code] = true
		}
	}
	// 前端求交结果最精确，优先并入（同时保留显式国家）。
	for _, code := range rule.EnforceCountries {
		if code != "" {
			seen[code] = true
		}
	}
	// 只有在没有前端求交结果时才用质心近似，避免两套口径叠加导致误伤邻国。
	if len(rule.EnforceCountries) == 0 {
		for code, ll := range Centroids {
			if code == "" || seen[code] {
				continue
			}
			// Centroids 值为 [经度, 纬度]
			if rule.match(Entry{Lat: ll[1], Lon: ll[0]}) {
				seen[code] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for code := range seen {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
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

// loadMask 启动时读取持久化配置（不存在/损坏时视为无屏蔽）。
// 兼容旧格式（只有国家/矩形、无 mode/block/allow 包裹）：整体当作 block 规则。
func (s *Service) loadMask() {
	b, err := os.ReadFile(s.maskPath())
	if err != nil {
		return
	}
	var cfg MaskConfig
	if json.Unmarshal(b, &cfg) == nil && (cfg.Mode != "" || !cfg.Block.Empty() || !cfg.Allow.Empty()) {
		cfg.normalize()
		if !cfg.Empty() {
			s.maskMu.Lock()
			s.mask = &cfg
			s.maskMu.Unlock()
		}
		return
	}
	// 旧格式回退：{countries,rects,polygons}
	var legacy MaskRule
	if json.Unmarshal(b, &legacy) == nil {
		legacy.normalize()
		if !legacy.Empty() {
			cfg = MaskConfig{Mode: MaskModeBlock, Block: legacy}
			s.maskMu.Lock()
			s.mask = &cfg
			s.maskMu.Unlock()
		}
	}
}

// Mask 返回当前配置（浅拷贝：切片不可变，SetMask 时整体替换指针）。
// 从未配置时返回 off（不使用），前端据此显示正常颜色的入口按钮。
func (s *Service) Mask() MaskConfig {
	s.maskMu.RLock()
	defer s.maskMu.RUnlock()
	if s.mask == nil {
		return MaskConfig{Mode: MaskModeOff}
	}
	return *s.mask
}

// SetMaskEnforcer 注入真实拦截实现（安全中心 nginx geo）。SetMask/ClearMask 保存后立即调用。
func (s *Service) SetMaskEnforcer(fn func(MaskConfig) error) {
	s.maskMu.Lock()
	s.maskEnforcer = fn
	s.maskMu.Unlock()
}

// SetMaskWarningSource 注入「真实拦截未生效原因」读取函数（安全中心持有 GeoIP/nginx 状态）。
// 返回空串表示已生效或无拦截意图。
func (s *Service) SetMaskWarningSource(fn func() string) {
	s.maskMu.Lock()
	s.maskWarnFn = fn
	s.maskMu.Unlock()
}

// SetMask 保存并生效配置；两套规则都空时等同清除（落盘为 off，不参与过滤）。
// 真实拦截同步失败时回滚（内存 + 落盘），避免「文件里存了拦截规则但实际没下发」的状态漂移。
func (s *Service) SetMask(cfg MaskConfig) error {
	if cfg.Empty() {
		cfg.Mode = MaskModeOff
	}
	cfg.normalize()
	path := s.maskPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	// 记录旧状态用于回滚（旧文件可能不存在）。
	oldBytes, oldErr := os.ReadFile(path)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	var ptr *MaskConfig
	if !cfg.Empty() {
		ptr = &cfg
	}
	s.maskMu.Lock()
	oldMask := s.mask
	s.mask = ptr
	enforcer := s.maskEnforcer
	s.maskMu.Unlock()
	if enforcer != nil {
		if err := enforcer(cfg); err != nil {
			// 回滚：规则文件与内存都恢复原样，前端据错误提示调整后重试。
			if oldErr == nil {
				_ = os.WriteFile(path, oldBytes, 0o644)
			} else {
				_ = os.Remove(path)
			}
			s.maskMu.Lock()
			s.mask = oldMask
			s.maskMu.Unlock()
			return fmt.Errorf("规则已保存，但同步真实拦截失败: %w", err)
		}
	}
	return nil
}

// ClearMask 清除全部规则（两套模式）并回到 off（不使用）。
func (s *Service) ClearMask() error { return s.SetMask(MaskConfig{}) }

// maskSnapshot 取当前配置指针（不可变），供热路径循环复用，避免逐条加锁。
func (s *Service) maskSnapshot() *MaskConfig {
	s.maskMu.RLock()
	m := s.mask
	s.maskMu.RUnlock()
	return m
}

// Masked 判断一条请求是否属于「不显示」范围（SSE 写出处据此标记红色流线）。
func (s *Service) Masked(e Entry) bool { return s.maskSnapshot().masked(e) }
