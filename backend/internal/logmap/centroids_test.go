package logmap

import "testing"

// TestCentroidsCoverage 质心表完整性回归。
//
// 背景：GeoIP Country 库没有 location 字段，所有请求坐标都靠 Centroids 回退。
// 曾经只列了 78 国，其余国家的坐标是 0,0，mask.match 把 (0,0) 当「无坐标」跳过，
// 表现为「在地图上画了区域却屏蔽不掉任何请求」。这里锁住三件事：
//  1. 覆盖足够多的国家（新表 240+，避免又被裁回几十个）；
//  2. 没有 (0,0) 这种占位坐标（0,0 在几内亚湾，没有国家质心会恰好落在这里）；
//  3. 经纬度在合法范围内，且几个已知国家的坐标方向没写反（历史上 AR/FR 的经纬度就是颠倒的）。
func TestCentroidsCoverage(t *testing.T) {
	if len(Centroids) < 200 {
		t.Fatalf("质心表只覆盖 %d 个国家，GeoIP 回退会大面积落 0,0（应为 240+）", len(Centroids))
	}
	for code, ll := range Centroids {
		lon, lat := ll[0], ll[1]
		if lon == 0 && lat == 0 {
			t.Errorf("%s 的质心是 (0,0)：会被当成无坐标而跳过区域判定", code)
		}
		if lon < -180 || lon > 180 || lat < -90 || lat > 90 {
			t.Errorf("%s 的质心越界: %v", code, ll)
		}
	}
	// 已知国家的粗略落点（容忍 ±8°）：主要用来抓「经纬度写反」这类错误。
	want := map[string][2]float64{
		"CN": {104, 35}, "US": {-99, 39}, "FR": {2.5, 46.5}, "AR": {-65, -35},
		"GB": {-2.5, 54}, "AU": {134, -25}, "BR": {-53, -11}, "JP": {138, 36.5},
		"RU": {99, 61}, "IN": {79, 22}, "ZA": {25, -29}, "CA": {-102, 58},
	}
	for code, w := range want {
		ll, ok := Centroids[code]
		if !ok {
			t.Errorf("缺少 %s 的质心", code)
			continue
		}
		if d := absDiff(ll[0], w[0]); d > 8 {
			t.Errorf("%s 经度 %.2f 偏离 %.0f（±8）——是否与纬度写反？", code, ll[0], w[0])
		}
		if d := absDiff(ll[1], w[1]); d > 8 {
			t.Errorf("%s 纬度 %.2f 偏离 %.0f（±8）——是否与经度写反？", code, ll[1], w[1])
		}
	}
}

func absDiff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}
