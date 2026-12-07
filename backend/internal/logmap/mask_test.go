package logmap

import (
	"testing"
	"time"

	"zjpanel/backend/internal/pkg"
)

func TestMaskRuleMatch(t *testing.T) {
	cases := []struct {
		name string
		mask *MaskRule
		e    Entry
		want bool
	}{
		{"nil 规则不命中", nil, Entry{Country: "US", Lat: 40, Lon: -100}, false},
		{"空规则不命中", &MaskRule{}, Entry{Country: "US", Lat: 40, Lon: -100}, false},
		{"国家命中", &MaskRule{Countries: []string{"US"}}, Entry{Country: "US", Lat: 1, Lon: 1}, true},
		{"国家不命中", &MaskRule{Countries: []string{"US"}}, Entry{Country: "CN", Lat: 1, Lon: 1}, false},
		{"矩形命中", &MaskRule{Rects: []MaskRect{{West: 100, East: 120, South: 20, North: 40}}}, Entry{Country: "CN", Lat: 30, Lon: 110}, true},
		{"矩形边界命中", &MaskRule{Rects: []MaskRect{{West: 100, East: 120, South: 20, North: 40}}}, Entry{Country: "CN", Lat: 20, Lon: 100}, true},
		{"矩形外不命中", &MaskRule{Rects: []MaskRect{{West: 100, East: 120, South: 20, North: 40}}}, Entry{Country: "CN", Lat: 50, Lon: 110}, false},
		// 0,0 视为无坐标：不能被覆盖赤道/本初子午线的图形误伤
		{"无坐标不参与矩形判定", &MaskRule{Rects: []MaskRect{{West: -10, East: 10, South: -10, North: 10}}}, Entry{Country: "unknown"}, false},
		{"无坐标仍按国家命中", &MaskRule{Countries: []string{"XX"}}, Entry{Country: "XX"}, true},
		{"多边形命中", &MaskRule{Polygons: [][]MaskPoint{{{0, 0}, {10, 0}, {10, 10}, {0, 10}}}}, Entry{Country: "CN", Lat: 5, Lon: 5}, true},
		{"多边形外", &MaskRule{Polygons: [][]MaskPoint{{{0, 0}, {10, 0}, {10, 10}, {0, 10}}}}, Entry{Country: "CN", Lat: 15, Lon: 5}, false},
	}
	for _, c := range cases {
		if got := c.mask.match(c.e); got != c.want {
			t.Errorf("%s: match=%v want %v", c.name, got, c.want)
		}
	}
}

func TestPointInPolygon(t *testing.T) {
	sq := []MaskPoint{{0, 0}, {10, 0}, {10, 10}, {0, 10}}
	cases := []struct {
		name string
		lon  float64
		lat  float64
		want bool
	}{
		{"内部", 5, 5, true},
		{"外部", 15, 5, false},
		{"外部负", -1, 5, false},
		{"顶点", 0, 0, true},
	}
	for _, c := range cases {
		if got := pointInPolygon(c.lon, c.lat, sq); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	tri := []MaskPoint{{0, 0}, {10, 0}, {0, 10}}
	if !pointInPolygon(2, 2, tri) {
		t.Error("三角形内部点未命中")
	}
	if pointInPolygon(8, 8, tri) {
		t.Error("三角形外部点被误判")
	}
	if pointInPolygon(1, 1, []MaskPoint{{0, 0}, {5, 5}}) {
		t.Error("顶点不足 3 个不应命中")
	}
}

func TestMaskConfigModes(t *testing.T) {
	e := Entry{Country: "US", Lat: 40, Lon: -100}
	// 屏蔽模式：命中即屏蔽
	block := &MaskConfig{Mode: MaskModeBlock, Block: MaskRule{Countries: []string{"US"}}}
	if !block.masked(e) {
		t.Error("屏蔽模式：命中 US 应被屏蔽")
	}
	if block.masked(Entry{Country: "CN", Lat: 1, Lon: 1}) {
		t.Error("屏蔽模式：CN 不应被屏蔽")
	}
	// 开放模式：未命中即屏蔽
	allow := &MaskConfig{Mode: MaskModeAllow, Allow: MaskRule{Countries: []string{"CN"}}}
	if !allow.masked(e) {
		t.Error("开放模式：US 不在白名单，应被屏蔽")
	}
	if allow.masked(Entry{Country: "CN", Lat: 1, Lon: 1}) {
		t.Error("开放模式：CN 在白名单，不应被屏蔽")
	}
	// 开放模式白名单为空 = 不启用
	emptyAllow := &MaskConfig{Mode: MaskModeAllow}
	if emptyAllow.masked(e) {
		t.Error("开放模式白名单为空时不应屏蔽任何请求")
	}
	// 不使用：规则保留但不参与过滤
	off := &MaskConfig{Mode: MaskModeOff, Block: MaskRule{Countries: []string{"US"}}}
	if off.masked(e) {
		t.Error("不使用模式：命中规则也不应屏蔽")
	}
	if !off.Active().Empty() {
		t.Error("不使用模式：Active 应为空规则")
	}
}

func TestMaskRuleNormalize(t *testing.T) {
	m := MaskRule{
		Countries: []string{"us", " US ", "usa", "cn", ""},
		Rects: []MaskRect{
			{West: 120, East: 100, South: 40, North: 20},     // 反向，应摆正
			{West: -200, East: 200, South: -100, North: 100}, // 超界，应夹取
		},
		Polygons: [][]MaskPoint{
			{{0, 0}, {1, 0}, {1, 0}, {1, 1}, {0, 0}}, // 相邻重复 + 首尾重复，应清理为 3 点
			{{0, 0}, {1, 1}},                         // 顶点不足，应丢弃
		},
	}
	m.normalize()
	if len(m.Countries) != 2 || m.Countries[0] != "US" || m.Countries[1] != "CN" {
		t.Fatalf("国家规范化错误: %v", m.Countries)
	}
	r0 := m.Rects[0]
	if r0.West != 100 || r0.East != 120 || r0.South != 20 || r0.North != 40 {
		t.Fatalf("矩形未摆正: %+v", r0)
	}
	r1 := m.Rects[1]
	if r1.West != -180 || r1.East != 180 || r1.South != -90 || r1.North != 90 {
		t.Fatalf("矩形未夹取: %+v", r1)
	}
	if len(m.Polygons) != 1 {
		t.Fatalf("多边形数量错误: %d", len(m.Polygons))
	}
	if len(m.Polygons[0]) != 3 {
		t.Fatalf("多边形顶点清理错误: %+v", m.Polygons[0])
	}
}

func TestMaskConfigNormalize(t *testing.T) {
	c := &MaskConfig{Mode: "bogus"}
	c.normalize()
	if c.Mode != MaskModeBlock {
		t.Fatalf("模式兜底错误: %s", c.Mode)
	}
	// off 必须保留，不能被兜底成 block
	off := &MaskConfig{Mode: MaskModeOff}
	off.normalize()
	if off.Mode != MaskModeOff {
		t.Fatalf("off 模式被改写: %s", off.Mode)
	}
}

// TestMaskOffRoundTrip 验证「不使用」只关闭过滤、不丢规则，且重启后仍保持 off。
func TestMaskOffRoundTrip(t *testing.T) {
	cfg := &pkg.Config{DataDir: t.TempDir()}
	s := &Service{cfg: cfg}
	rule := MaskRule{Countries: []string{"US"}}
	if err := s.SetMask(MaskConfig{Mode: MaskModeOff, Block: rule}); err != nil {
		t.Fatalf("SetMask: %v", err)
	}
	if s.Masked(Entry{Country: "US", Lat: 40, Lon: -100}) {
		t.Error("off 模式下命中规则不应被屏蔽")
	}
	got := s.Mask()
	if got.Mode != MaskModeOff {
		t.Fatalf("off 模式未生效: %s", got.Mode)
	}
	// 重启（重新 loadMask）后仍是 off，规则保留
	s2 := &Service{cfg: cfg}
	s2.loadMask()
	got2 := s2.Mask()
	if got2.Mode != MaskModeOff || len(got2.Block.Countries) != 1 || got2.Block.Countries[0] != "US" {
		t.Fatalf("重启后配置丢失: %+v", got2)
	}
	// 切回屏蔽模式：规则立刻恢复生效
	if err := s2.SetMask(MaskConfig{Mode: MaskModeBlock, Block: rule}); err != nil {
		t.Fatalf("SetMask block: %v", err)
	}
	if !s2.Masked(Entry{Country: "US", Lat: 40, Lon: -100}) {
		t.Error("屏蔽模式恢复后应重新屏蔽 US")
	}
}

// TestSummaryMaskModes 验证摘要聚合按模式过滤：block/allow 只留下该显示的一侧，off 全部显示。
func TestSummaryMaskModes(t *testing.T) {
	summaryWith := func(cfg MaskConfig) *Summary {
		s := &Service{
			cfg: &pkg.Config{DataDir: t.TempDir()},
			geo: NewGeoIP(t.TempDir()),
			// 固定服务器位置，避免 Summary 触发出站 IP 探测/在线反查
			locState: &serverLocState{Manual: &ServerLoc{Source: "manual"}},
			ringN:    8, ring: make([]Entry, 8),
		}
		now := time.Now()
		s.ring[0] = Entry{Country: "US", Lat: 40, Lon: -100, Site: "a", Status: 200, Time: now}
		s.ring[1] = Entry{Country: "CN", Lat: 30, Lon: 110, Site: "a", Status: 200, Time: now}
		s.head = 2
		s.count = 2
		s.mask = &cfg
		return s.Summary(60, 10, false)
	}
	check := func(name string, sum *Summary, wantTotal, wantMasked int64, wantCountry string) {
		t.Helper()
		if sum.Total != wantTotal || sum.MaskedTotal != wantMasked {
			t.Fatalf("%s: total=%d masked=%d，期望 total=%d masked=%d", name, sum.Total, sum.MaskedTotal, wantTotal, wantMasked)
		}
		if len(sum.Countries) != 1 || sum.Countries[0].Country != wantCountry {
			t.Fatalf("%s: 国家聚合=%+v，期望只剩 %s", name, sum.Countries, wantCountry)
		}
		if len(sum.Recent) != 1 || sum.Recent[0].Country != wantCountry {
			t.Fatalf("%s: recent=%+v，期望只剩 %s", name, sum.Recent, wantCountry)
		}
	}
	// 屏蔽模式：US 不显示，只剩 CN
	check("block", summaryWith(MaskConfig{Mode: MaskModeBlock, Block: MaskRule{Countries: []string{"US"}}}), 1, 1, "CN")
	// 开放模式：白名单 CN，US 不显示
	check("allow", summaryWith(MaskConfig{Mode: MaskModeAllow, Allow: MaskRule{Countries: []string{"CN"}}}), 1, 1, "CN")
	// 不使用：规则保留但不生效，两条都显示
	sum := summaryWith(MaskConfig{Mode: MaskModeOff, Block: MaskRule{Countries: []string{"US"}}})
	if sum.Total != 2 || sum.MaskedTotal != 0 || len(sum.Countries) != 2 || len(sum.Recent) != 2 {
		t.Fatalf("off: total=%d masked=%d countries=%d recent=%d，期望全部显示", sum.Total, sum.MaskedTotal, len(sum.Countries), len(sum.Recent))
	}
}

func TestMaskEnforcedCountries(t *testing.T) {
	jp := Centroids["JP"]
	rect := MaskRect{West: jp[0] - 1, East: jp[0] + 1, South: jp[1] - 1, North: jp[1] + 1}
	has := func(list []string, code string) bool {
		for _, c := range list {
			if c == code {
				return true
			}
		}
		return false
	}
	// block：显式国家 + 矩形质心命中的国家
	block := MaskConfig{Mode: MaskModeBlock, Enforce: true, Block: MaskRule{
		Countries: []string{"US"}, Rects: []MaskRect{rect},
	}}
	got := block.EnforcedCountries()
	if !has(got, "US") || !has(got, "JP") {
		t.Fatalf("block 模式应包含 US/JP，实际 %v", got)
	}
	// allow：同样按当前放行规则取国家；未启用（off）时返回空
	allow := MaskConfig{Mode: MaskModeAllow, Enforce: true, Allow: MaskRule{Countries: []string{"CN"}}}
	if got := allow.EnforcedCountries(); len(got) != 1 || got[0] != "CN" {
		t.Fatalf("allow 模式应只含 CN，实际 %v", got)
	}
	off := MaskConfig{Mode: MaskModeOff, Enforce: true, Block: MaskRule{Countries: []string{"US"}}}
	if got := off.EnforcedCountries(); len(got) != 0 {
		t.Fatalf("off 模式不应产生拦截国家，实际 %v", got)
	}
	// 关闭模式时必须清除 Enforce，避免规则保留但状态误导
	off.normalize()
	if off.Enforce {
		t.Fatal("off 模式 normalize 后应清除 Enforce")
	}
}
