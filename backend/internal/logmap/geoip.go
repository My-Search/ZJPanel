package logmap

import (
	"net"
	"os"
	"path/filepath"
	"sync"

	maxminddb "github.com/oschwald/maxminddb-golang"
)

// GeoIP GeoLite2-Country 查询器（mmdb 缺失时全部返回 unknown）。

type GeoIP struct {
	mu   sync.RWMutex
	db   *maxminddb.Reader
	path string
}

type mmdbCountry struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
}

// mmdbLoc City 库中的位置记录（Country 库缺 city/location 字段时为零值，调用方自行回退）。
type mmdbLoc struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	City struct {
		Names struct {
			En string `maxminddb:"en"`
		} `maxminddb:"names"`
	} `maxminddb:"city"`
	Subdivisions []struct {
		Names struct {
			En string `maxminddb:"en"`
		} `maxminddb:"names"`
	} `maxminddb:"subdivisions"`
	Location struct {
		Latitude  float64 `maxminddb:"latitude"`
		Longitude float64 `maxminddb:"longitude"`
	} `maxminddb:"location"`
}

func NewGeoIP(dataDir string) *GeoIP {
	g := &GeoIP{path: filepath.Join(dataDir, "geoip", "GeoLite2-Country.mmdb")}
	g.reload()
	return g
}

func (g *GeoIP) reload() {
	db, err := maxminddb.Open(g.path)
	g.mu.Lock()
	if err == nil {
		g.db = db
	} else {
		g.db = nil
	}
	g.mu.Unlock()
}

func (g *GeoIP) Loaded() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.db != nil
}

func (g *GeoIP) Path() string { return g.path }

// Reload 重新加载 mmdb（上传/下载后调用）。
func (g *GeoIP) Reload() { g.reload() }

func (g *GeoIP) LookupCountry(ipStr string) string {
	g.mu.RLock()
	db := g.db
	g.mu.RUnlock()
	if db == nil {
		return "unknown"
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return "unknown"
	}
	var rec mmdbCountry
	if err := db.Lookup(ip, &rec); err != nil || rec.Country.ISOCode == "" {
		return "unknown"
	}
	return rec.Country.ISOCode
}

// LookupLocation 查询 IP 的国家、城市与经纬度（Country 库或库中无记录时 city 为空、坐标为零值）。
func (g *GeoIP) LookupLocation(ipStr string) (string, string, [2]float64) {
	g.mu.RLock()
	db := g.db
	g.mu.RUnlock()
	if db == nil {
		return "unknown", "", [2]float64{}
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return "unknown", "", [2]float64{}
	}
	var rec mmdbLoc
	if err := db.Lookup(ip, &rec); err != nil {
		return "unknown", "", [2]float64{}
	}
	city := rec.City.Names.En
	if city == "" && len(rec.Subdivisions) > 0 {
		city = rec.Subdivisions[0].Names.En // 城市名缺失时退到一级行政区
	}
	return rec.Country.ISOCode, city, [2]float64{rec.Location.Latitude, rec.Location.Longitude}
}

// OutboundIP 探测本机对外出口 IP（UDP dial 不实际发包，仅取路由源地址）。
func OutboundIP() string {
	conn, err := net.Dial("udp", "8.8.8.8:53")
	if err != nil {
		return ""
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

func (g *GeoIP) MMDBSize() int64 {
	if fi, err := os.Stat(g.path); err == nil {
		return fi.Size()
	}
	return 0
}

// Centroids 国家/地区质心坐标（请求流向图 + 展示屏蔽的区域判定用）。
//
// 为什么必须覆盖全部国家：GeoLite2-Country 库不含 location 字段，所有 IP 的坐标都来自
// 这张表的国家质心回退。此前只列了 78 国，其余国家（格鲁吉亚、亚美尼亚、文莱、非洲/中南美
// 大部分国家…）坐标落到 (0,0)，mask.match 会把 (0,0) 当成「无坐标」直接跳过矩形/多边形
// 判定——表现为「在地图上画了区域、却没屏蔽掉任何请求」。
//
// 数据来源：world.json 每个国家「面积最大的一块陆块」的面积加权质心（不用全部陆块合计，
// 否则法属圭亚那会把法国拉到西经 2.7°、阿拉斯加会把美国拉到西北）。world.json 未单列的地区
// （港澳台、梵蒂冈、留尼汪等）手工补。修改时请同步 frontend/src/utils/countries.ts。
var Centroids = map[string][2]float64{
	"AD": {1.56, 42.54},
	"AE": {54.3, 23.9},
	"AF": {66, 33.84},
	"AG": {-61.81, 17.08},
	"AI": {-63.06, 18.22},
	"AL": {20.05, 41.14},
	"AM": {44.91, 40.3},
	"AO": {17.56, -12.33},
	"AQ": {0, -80},
	"AR": {-65.16, -35.18},
	"AS": {-170.7, -14.31},
	"AT": {14.13, 47.58},
	"AU": {134.36, -25.58},
	"AX": {19.94, 60.24},
	"AZ": {47.66, 40.33},
	"BA": {17.77, 44.18},
	"BB": {-59.55, 13.17},
	"BD": {90.22, 23.91},
	"BE": {4.64, 50.63},
	"BF": {-1.76, 12.27},
	"BG": {25.22, 42.77},
	"BH": {50.54, 26.05},
	"BI": {29.88, -3.36},
	"BJ": {2.33, 9.64},
	"BL": {-62.85, 17.9},
	"BM": {-64.75, 32.32},
	"BN": {114.58, 4.51},
	"BO": {-64.69, -16.71},
	"BQ": {-68.3, 12.2},
	"BR": {-53.12, -10.84},
	"BS": {-78.03, 24.71},
	"BT": {90.4, 27.41},
	"BV": {3.4, -54.42},
	"BW": {23.79, -22.18},
	"BY": {28.03, 53.52},
	"BZ": {-88.72, 17.18},
	"CA": {-102.37, 57.93},
	"CC": {96.83, -12.17},
	"CD": {23.64, -2.88},
	"CF": {20.46, 6.56},
	"CG": {15.22, -0.84},
	"CH": {8.2, 46.8},
	"CK": {-159.78, -21.24},
	"CL": {-71.3, -35.7},
	"CM": {12.74, 5.69},
	"CN": {103.73, 36.56},
	"CO": {-73.08, 3.91},
	"CR": {-84.19, 9.97},
	"CU": {-78.94, 21.62},
	"CV": {-23.62, 15.07},
	"CW": {-68.97, 12.19},
	"CX": {105.63, -10.49},
	"CY": {32.97, 34.91},
	"CZ": {15.33, 49.72},
	"DE": {10.38, 51.08},
	"DJ": {42.56, 11.76},
	"DK": {9.37, 56.25},
	"DM": {-61.35, 15.43},
	"DO": {-70.53, 18.9},
	"DZ": {2.62, 28.16},
	"EC": {-78.39, -1.44},
	"EE": {25.84, 58.68},
	"EG": {29.86, 26.5},
	"EH": {-13.1, 24.73},
	"ER": {38.82, 15.36},
	"ES": {-3.56, 40.4},
	"ET": {39.61, 8.62},
	"FI": {26.29, 64.5},
	"FJ": {177.98, -17.82},
	"FK": {-58.78, -51.74},
	"FM": {158.23, 6.88},
	"FO": {-6.86, 62.17},
	"FR": {2.46, 46.61},
	"GA": {11.79, -0.59},
	"GB": {-2.49, 53.92},
	"GD": {-61.68, 12.14},
	"GE": {43.51, 42.17},
	"GF": {-53.13, 3.93},
	"GG": {-2.58, 49.46},
	"GH": {-1.22, 7.95},
	"GL": {-41.35, 74.71},
	"GM": {-15.44, 13.45},
	"GN": {-10.94, 10.43},
	"GP": {-61.55, 16.25},
	"GQ": {10.48, 1.56},
	"GR": {22.58, 39.48},
	"GS": {-36.63, -54.39},
	"GT": {-90.36, 15.7},
	"GU": {144.79, 13.45},
	"GW": {-14.92, 12.07},
	"GY": {-58.99, 4.79},
	"HK": {114.17, 22.32},
	"HM": {73.52, -53.09},
	"HN": {-86.61, 14.82},
	"HR": {16.47, 45.15},
	"HT": {-72.68, 18.91},
	"HU": {19.4, 47.17},
	"ID": {114.01, -0.19},
	"IE": {-8.13, 53.18},
	"IL": {35, 31.45},
	"IM": {-4.54, 54.22},
	"IN": {79.33, 22.36},
	"IO": {72.44, -7.35},
	"IQ": {43.75, 33.04},
	"IR": {54.27, 32.58},
	"IS": {-18.54, 64.99},
	"IT": {12.15, 43.52},
	"JE": {-2.16, 49.22},
	"JM": {-77.32, 18.16},
	"JO": {36.76, 31.24},
	"JP": {137.99, 36.65},
	"KE": {37.79, 0.6},
	"KG": {74.54, 41.46},
	"KH": {104.91, 12.72},
	"KI": {-157.35, 1.88},
	"KM": {43.35, -11.64},
	"KP": {127.2, 40.15},
	"KR": {127.87, 36.45},
	"KW": {47.57, 29.31},
	"KY": {-81.29, 19.31},
	"KZ": {67.27, 48.16},
	"LA": {103.74, 18.51},
	"LB": {35.86, 33.91},
	"LC": {-60.96, 13.89},
	"LI": {9.51, 47.13},
	"LK": {80.69, 7.63},
	"LR": {-9.32, 6.45},
	"LS": {28.23, -29.58},
	"LT": {23.9, 55.33},
	"LU": {6.07, 49.76},
	"LV": {24.92, 56.85},
	"LY": {18, 27.03},
	"MA": {-6.25, 31.95},
	"MD": {28.45, 47.18},
	"ME": {19.22, 42.79},
	"MF": {-63.08, 18.08},
	"MG": {46.7, -19.38},
	"MH": {171.18, 7.13},
	"MK": {21.69, 41.59},
	"ML": {-3.54, 17.35},
	"MM": {96.49, 21.24},
	"MN": {103.06, 46.82},
	"MO": {113.55, 22.2},
	"MP": {145.76, 15.2},
	"MQ": {-61.02, 14.64},
	"MR": {-10.36, 20.25},
	"MS": {-62.19, 16.75},
	"MT": {14.45, 35.88},
	"MU": {57.57, -20.27},
	"MW": {34.29, -13.22},
	"MX": {-102.49, 23.93},
	"MY": {114.72, 3.62},
	"MZ": {35.53, -17.29},
	"NA": {17.22, -22.13},
	"NC": {165.48, -21.32},
	"NE": {9.39, 17.42},
	"NF": {167.95, -29.03},
	"NG": {8.09, 9.6},
	"NI": {-85.04, 12.84},
	"NL": {5.64, 52.29},
	"NO": {13.91, 64.23},
	"NP": {83.92, 28.25},
	"NR": {166.93, -0.52},
	"NU": {-169.86, -19.04},
	"NZ": {170.54, -43.97},
	"OM": {56.1, 20.58},
	"PA": {-80.15, 8.53},
	"PE": {-74.39, -9.15},
	"PF": {-149.42, -17.66},
	"PG": {144.26, -6.61},
	"PH": {121.41, 15.97},
	"PK": {68.7, 29.27},
	"PL": {19.39, 52.12},
	"PM": {-56.34, 46.92},
	"PR": {-66.5, 18.23},
	"PS": {35.25, 31.97},
	"PT": {-7.98, 39.65},
	"PW": {134.59, 7.54},
	"PY": {-58.4, -23.22},
	"QA": {51.18, 25.31},
	"RE": {55.54, -21.13},
	"RO": {24.97, 45.85},
	"RS": {20.8, 44.02},
	"RU": {99.07, 61.65},
	"RW": {29.93, -1.99},
	"SA": {44.53, 24.12},
	"SB": {160.16, -9.63},
	"SC": {55.47, -4.66},
	"SD": {29.94, 15.99},
	"SE": {16.74, 62.83},
	"SG": {103.81, 1.37},
	"SH": {-5.73, -15.97},
	"SI": {14.8, 46.11},
	"SJ": {15.65, 78.22},
	"SK": {19.47, 48.7},
	"SL": {-11.78, 8.56},
	"SN": {-14.47, 14.36},
	"SO": {45.85, 6.07},
	"SR": {-55.91, 4.12},
	"SS": {30.24, 7.3},
	"ST": {6.61, 0.22},
	"SV": {-88.89, 13.75},
	"SX": {-63.05, 18.04},
	"SY": {38.53, 35.03},
	"SZ": {31.48, -26.55},
	"TC": {-72.27, 21.8},
	"TD": {18.65, 15.33},
	"TF": {69.51, -49.3},
	"TG": {0.96, 8.51},
	"TH": {101.01, 15.12},
	"TJ": {71, 38.53},
	"TK": {-171.85, -9.2},
	"TL": {125.91, -8.81},
	"TM": {59.38, 39.11},
	"TN": {9.55, 34.12},
	"TO": {-175.2, -21.18},
	"TR": {35.42, 38.99},
	"TT": {-61.29, 10.43},
	"TV": {179.2, -8.52},
	"TW": {120.96, 23.7},
	"TZ": {34.79, -6.28},
	"UA": {31.39, 49},
	"UG": {32.37, 1.28},
	"UM": {-166.64, 19.28},
	"US": {-99.14, 39.53},
	"UY": {-56.02, -32.8},
	"UZ": {63.13, 41.76},
	"VA": {12.45, 41.9},
	"VC": {-61.19, 13.27},
	"VE": {-66.18, 7.12},
	"VG": {-64.62, 18.42},
	"VI": {-64.75, 17.75},
	"VN": {106.31, 16.66},
	"VU": {166.86, -15.25},
	"WF": {-176.2, -13.3},
	"WS": {-172.44, -13.63},
	"XK": {21, 42.6},
	"YE": {47.55, 15.93},
	"YT": {45.17, -12.83},
	"ZA": {25.16, -29.01},
	"ZM": {27.77, -13.46},
	"ZW": {29.85, -19.01},
}
