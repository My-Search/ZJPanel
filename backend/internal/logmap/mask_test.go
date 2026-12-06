package logmap

import "testing"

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
}
