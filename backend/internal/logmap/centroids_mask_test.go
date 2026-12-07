package logmap

import (
	"testing"
	"zjpanel/backend/internal/pkg"
)

// TestMaskMatchesSmallCountryCentroid 回归：只有国家质心坐标的小国（此前质心表里没有、
// 坐标为 0,0 而被跳过区域判定）现在必须能被矩形/多边形规则命中。
func TestMaskMatchesSmallCountryCentroid(t *testing.T) {
	// 高加索一带的矩形（亚美尼亚 44.9,40.3 / 格鲁吉亚 43.5,42.2 都在内）
	cfg := &MaskConfig{Mode: MaskModeBlock, Block: MaskRule{
		Rects: []MaskRect{{West: 40, East: 48, South: 38, North: 44}},
	}}
	// 这些国家的质心必须存在且非 (0,0)，否则命中判定会被跳过
	for _, code := range []string{"AM", "GE", "AZ", "BN", "LA", "KH", "MM", "NP", "BO", "PY", "UY"} {
		c, ok := Centroids[code]
		if !ok {
			t.Fatalf("%s 缺质心", code)
		}
		if c[0] == 0 && c[1] == 0 {
			t.Fatalf("%s 质心为 (0,0)", code)
		}
	}
	am := Centroids["AM"]
	if !cfg.masked(Entry{Country: "AM", Lat: am[1], Lon: am[0]}) {
		t.Fatalf("亚美尼亚质心 %v 应落在高加索矩形内（此前会因质心缺失而漏判）", am)
	}
	// 反向：不在矩形内的国家不应被命中
	cn := Centroids["CN"]
	if cfg.masked(Entry{Country: "CN", Lat: cn[1], Lon: cn[0]}) {
		t.Fatal("中国不应被高加索矩形命中")
	}
}

// TestLookupGeoCentroidFallback 服务在无 mmdb 时不能崩，且质心表可用于坐标回退。
func TestLookupGeoCentroidFallback(t *testing.T) {
	s := New(&pkg.Config{DataDir: t.TempDir()}) // 无 mmdb：LookupLocation 返回 unknown
	defer s.Close()
	if country, _, _, _ := s.lookupGeo("8.8.8.8"); country != "unknown" {
		t.Fatalf("无 mmdb 时应返回 unknown，得到 %q", country)
	}
	for _, code := range []string{"CN", "US", "FR", "AR", "AM", "GE"} {
		c, ok := Centroids[code]
		if !ok || (c[0] == 0 && c[1] == 0) {
			t.Errorf("%s 质心缺失或为零值: %v", code, c)
		}
	}
}
