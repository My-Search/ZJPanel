package logmap

import "testing"

func TestMaskRuleMatch(t *testing.T) {
	cases := []struct {
		name string
		mask *MaskRule
		e    Entry
		want bool
	}{
		{"nil 规则不屏蔽", nil, Entry{Country: "US", Lat: 40, Lon: -100}, false},
		{"空规则不屏蔽", &MaskRule{}, Entry{Country: "US", Lat: 40, Lon: -100}, false},
		{"国家命中", &MaskRule{Countries: []string{"US"}}, Entry{Country: "US", Lat: 1, Lon: 1}, true},
		{"国家不命中", &MaskRule{Countries: []string{"US"}}, Entry{Country: "CN", Lat: 1, Lon: 1}, false},
		{"矩形命中", &MaskRule{Rects: []MaskRect{{West: 100, East: 120, South: 20, North: 40}}}, Entry{Country: "CN", Lat: 30, Lon: 110}, true},
		{"矩形边界命中", &MaskRule{Rects: []MaskRect{{West: 100, East: 120, South: 20, North: 40}}}, Entry{Country: "CN", Lat: 20, Lon: 100}, true},
		{"矩形外不命中", &MaskRule{Rects: []MaskRect{{West: 100, East: 120, South: 20, North: 40}}}, Entry{Country: "CN", Lat: 50, Lon: 110}, false},
		// 0,0 视为无坐标：不能被覆盖赤道/本初子午线的矩形误伤
		{"无坐标不参与矩形判定", &MaskRule{Rects: []MaskRect{{West: -10, East: 10, South: -10, North: 10}}}, Entry{Country: "unknown"}, false},
		// 但国家规则仍能命中无坐标请求
		{"无坐标仍按国家命中", &MaskRule{Countries: []string{"XX"}}, Entry{Country: "XX"}, true},
	}
	for _, c := range cases {
		if got := c.mask.match(c.e); got != c.want {
			t.Errorf("%s: match=%v want %v", c.name, got, c.want)
		}
	}
}

func TestMaskRuleNormalize(t *testing.T) {
	m := MaskRule{
		Countries: []string{"us", " US ", "usa", "cn", ""},
		Rects: []MaskRect{
			{West: 120, East: 100, South: 40, North: 20},     // 反向，应摆正
			{West: -200, East: 200, South: -100, North: 100}, // 超界，应夹取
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
}
