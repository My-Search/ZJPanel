package sitecheck

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/model"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:sitecheck_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Setting{}, &model.Site{}, &model.ComposeProject{}, &model.SiteCheckConfig{}, &model.SiteCheckState{}, &model.SiteCheckSample{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return db
}

func result(status string, code int) Result {
	r := Result{Status: status, Code: code, CertDays: -1, CheckedAt: time.Now()}
	if status != StatusOnline {
		r.Error = "connection refused"
		r.ErrorType = ErrorTypeConnectionRefused
	}
	return r
}

func setThreshold(t *testing.T, db *gorm.DB, siteID uint) {
	t.Helper()
	cfg := model.SiteCheckConfig{
		SiteID: siteID, Enabled: true, FollowRedirects: true, MaxRedirects: 3,
		ExpectedStatus: []int{200}, AlertEnabled: true,
		AlertStatusCodes: []int{502, 503, 504}, AlertNetworkErrors: true,
		AlertFailureThreshold: 1, AlertRecoveryEnabled: true,
	}
	if err := db.Create(&cfg).Error; err != nil {
		t.Fatal(err)
	}
}

// 停用应用下的站点掉线不发 sitecheck.down；正常应用的站点照常发。
func TestDisabledProjectSuppressesDownEvent(t *testing.T) {
	db := testDB(t)
	p := model.ComposeProject{Name: "stopped", Dir: "/tmp/stopped", Disabled: true}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	site := model.Site{Domain: "off.example", Type: "proxy", ComposeProjectID: &p.ID}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	setThreshold(t, db, site.ID)

	b := bus.New()
	var down []string
	b.Subscribe("sitecheck.down", func(p map[string]any) { down = append(down, fmt.Sprint(p["domain"])) })

	s := New(db, b, nil)
	online := true
	s.prober = func(st model.Site, _ checkConfig) Result {
		if online {
			return result(StatusOnline, 200)
		}
		return result(StatusOffline, 0)
	}
	s.probeAll() // 基线 online
	online = false
	s.probeAll() // 掉线，但应用已停用
	if len(down) != 0 {
		t.Fatalf("停用应用站点不应告警，实际收到 %v", down)
	}

	normal := model.Site{Domain: "live.example", Type: "proxy"}
	if err := db.Create(&normal).Error; err != nil {
		t.Fatal(err)
	}
	setThreshold(t, db, normal.ID)
	s.Reload()
	online = true
	s.probeAll()
	online = false
	s.probeAll()
	if len(down) != 1 || down[0] != normal.Domain {
		t.Fatalf("正常站点掉线应告警，实际 %v", down)
	}
}

// 探测全轮：停用项目状态落库，但不发掉线事件。
func TestProbeAllPersistsAndRespectsDisabled(t *testing.T) {
	db := testDB(t)
	p := model.ComposeProject{Name: "stopped", Dir: "/tmp/p2", Disabled: true}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	site := model.Site{Domain: "off2.example", Type: "proxy", ComposeProjectID: &p.ID}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	setThreshold(t, db, site.ID)
	b := bus.New()
	gotDown := 0
	b.Subscribe("sitecheck.down", func(map[string]any) { gotDown++ })

	s := New(db, b, nil)
	online := true
	s.prober = func(st model.Site, _ checkConfig) Result {
		if online {
			return result(StatusOnline, 200)
		}
		return result(StatusOffline, 0)
	}
	s.probeAll()
	online = false
	s.probeAll()
	if gotDown != 0 {
		t.Fatalf("停用应用探测全轮不应告警，实际 %d 次", gotDown)
	}
	var rec model.Site
	if err := db.First(&rec, site.ID).Error; err != nil {
		t.Fatal(err)
	}
	if rec.CheckStatus != "offline" {
		t.Fatalf("探测结果应落库，实际 %q", rec.CheckStatus)
	}
}

// 主动全量探测（一切安好）：结果同步返回并落库，但不制造 down 告警。
func TestProbeAllNowSilent(t *testing.T) {
	db := testDB(t)
	site := model.Site{Domain: "now.example", Type: "proxy"}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	setThreshold(t, db, site.ID)
	b := bus.New()
	gotDown := 0
	b.Subscribe("sitecheck.down", func(map[string]any) { gotDown++ })

	s := New(db, b, nil)
	online := true
	s.prober = func(st model.Site, _ checkConfig) Result {
		if online {
			return result(StatusOnline, 200)
		}
		return result(StatusOffline, 0)
	}
	s.probeAll()
	online = false
	out, err := s.ProbeAllNow()
	if err != nil {
		t.Fatal(err)
	}
	if out[site.Domain] == nil || out[site.Domain].Status != StatusOffline {
		t.Fatalf("主动探测应返回最新结果，实际 %+v", out)
	}
	if gotDown != 0 {
		t.Fatalf("主动探测不应告警，实际 %d 次", gotDown)
	}
	var rec model.Site
	if err := db.First(&rec, site.ID).Error; err != nil {
		t.Fatal(err)
	}
	if rec.CheckStatus != "offline" {
		t.Fatalf("主动探测结果应落库，实际 %q", rec.CheckStatus)
	}
}

// 告警只在状态真正变化时发送：异常确认一次、恢复一次，持续异常不重复。
func TestEvaluateStateOnlyOnStatusChange(t *testing.T) {
	cfg := checkConfig{
		AlertEnabled: true, AlertStatusCodes: []int{502, 503, 504}, AlertNetworkErrors: true,
		AlertFailureThreshold: 2, AlertRecoveryEnabled: true,
	}
	offline := Result{Domain: "a", Status: StatusOffline, CertDays: -1}
	online := Result{Domain: "a", Status: StatusOnline, Code: 200, CertDays: -1}
	now := time.Now()
	st, acts := evaluateState(model.SiteCheckState{SiteID: 1}, cfg, offline, false, true, now)
	if st.ConsecutiveFailures != 1 || len(acts) != 0 || st.FailureNotified {
		t.Fatalf("第一次失败不应告警: %+v %+v", st, acts)
	}
	now = now.Add(time.Minute)
	st, acts = evaluateState(st, cfg, offline, false, true, now)
	if len(acts) != 1 || acts[0].topic != "sitecheck.down" || !st.FailureNotified {
		t.Fatalf("第二次失败应告警: %+v %+v", st, acts)
	}
	// 故障持续期间（哪怕过去很久）不再重复告警
	now = now.Add(24 * time.Hour)
	st, acts = evaluateState(st, cfg, offline, false, true, now)
	if len(acts) != 0 || !st.FailureNotified {
		t.Fatalf("持续故障不应重复告警: %+v %+v", st, acts)
	}
	// 暂停监控（应用停用等）不清已通知标记
	st, acts = evaluateState(st, cfg, offline, true, true, now)
	if len(acts) != 0 || !st.FailureNotified {
		t.Fatalf("暂停监控不应清掉已通知状态: %+v %+v", st, acts)
	}
	// 恢复监控后仍然异常：状态没有变化，不重复告警
	now = now.Add(time.Minute)
	st, acts = evaluateState(st, cfg, offline, false, true, now)
	if len(acts) != 0 {
		t.Fatalf("恢复监控后仍异常不应重复告警: %+v", acts)
	}
	// 恢复
	now = now.Add(time.Minute)
	st, acts = evaluateState(st, cfg, online, false, true, now)
	if len(acts) != 1 || acts[0].topic != "sitecheck.up" || st.ConsecutiveFailures != 0 || st.FailureNotified {
		t.Fatalf("恢复应通知并清零: %+v %+v", st, acts)
	}
	// 再次异常 → 重新计数，达到阈值再通知一次
	st, acts = evaluateState(st, cfg, offline, false, true, now.Add(time.Minute))
	if len(acts) != 0 || st.ConsecutiveFailures != 1 {
		t.Fatalf("新一轮第一次失败不应告警: %+v %+v", st, acts)
	}
	st, acts = evaluateState(st, cfg, offline, false, true, now.Add(2*time.Minute))
	if len(acts) != 1 || acts[0].topic != "sitecheck.down" {
		t.Fatalf("新一轮达到阈值应再次告警: %+v %+v", st, acts)
	}
}

func TestAlertFailurePolicy(t *testing.T) {
	cfg := checkConfig{AlertEnabled: true, AlertStatusCodes: []int{502, 503, 504}, AlertNetworkErrors: true}
	cases := []struct {
		name string
		res  Result
		want bool
	}{
		{"网络错误", Result{Status: StatusError, Code: 0}, true},
		{"告警状态码", Result{Status: StatusOffline, Code: 502}, true},
		{"非告警 404", Result{Status: StatusOffline, Code: 404}, false},
		{"内容失败 200", Result{Status: StatusOffline, Code: 200, ErrorType: ErrorTypeContent}, true},
		{"请求构造失败", Result{Status: StatusError, Code: 0, ErrorType: ErrorTypeRequest}, true},
		{"在线", Result{Status: StatusOnline, Code: 200}, false},
	}
	for _, tc := range cases {
		if got := isAlertFailure(cfg, tc.res); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestBuildTargetKeepsDomainForSNI(t *testing.T) {
	site := model.Site{Domain: "example.com", SSL: true}
	target, loopback, port, err := buildTarget(site, checkConfig{Path: "/health"})
	if err != nil {
		t.Fatal(err)
	}
	if target != "https://example.com/health" || !loopback || port != "443" {
		t.Fatalf("HTTPS 回环探测应保留域名用于 SNI，实际 %q loopback=%v port=%q", target, loopback, port)
	}
	target, loopback, _, _ = buildTarget(site, checkConfig{TargetURL: "https://public.example.com/healthz", Path: "/"})
	if target != "https://public.example.com/healthz" || loopback {
		t.Fatalf("自定义目标应走公网，实际 %q loopback=%v", target, loopback)
	}
}

func TestProbeStatusAndContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			_, _ = w.Write([]byte("hello"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	site := model.Site{Domain: "example.com"}
	s := New(nil, nil, nil)

	base := model.SiteCheckConfig{SiteID: 1, Enabled: true, TargetURL: srv.URL + "/ok", ExpectedStatus: []int{200}, ExpectedText: "hello"}
	res := s.probe(site, effectiveConfig(site, base, DefaultSettings()))
	if res.Status != StatusOnline || res.Code != 200 {
		t.Fatalf("应在线: %+v", res)
	}

	base.ExpectedText = "missing"
	res = s.probe(site, effectiveConfig(site, base, DefaultSettings()))
	if res.Status != StatusOffline || res.ErrorType != ErrorTypeContent {
		t.Fatalf("内容不匹配应判离线: %+v", res)
	}

	base = model.SiteCheckConfig{SiteID: 1, Enabled: true, TargetURL: srv.URL + "/missing", ExpectedStatus: []int{200}}
	res = s.probe(site, effectiveConfig(site, base, DefaultSettings()))
	if res.Status != StatusOffline || res.ErrorType != ErrorTypeStatusCode || res.Code != 404 {
		t.Fatalf("非期望状态码应判离线: %+v", res)
	}
}

func TestSamplesDownsampleKeepsAvailability(t *testing.T) {
	db := testDB(t)
	site := model.Site{Domain: "hist.example", Type: "proxy"}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 0; i < 10; i++ {
		st := StatusOnline
		if i%2 == 0 {
			st = StatusOffline
		}
		if err := db.Create(&model.SiteCheckSample{
			SiteID: site.ID, At: now.Add(time.Duration(i) * time.Minute), Status: st,
			Code: 200, LatencyMs: int64(10 + i), CertDays: 20,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	s := New(db, nil, nil)
	points, err := s.Samples(site.ID, now.Add(-time.Hour), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 3 {
		t.Fatalf("应聚合成 3 个点，实际 %d", len(points))
	}
	total, online := 0, 0
	for _, p := range points {
		total += p.Total
		online += p.Online
	}
	if total != 10 || online != 5 {
		t.Fatalf("聚合后应保留 Total/Online，实际 total=%d online=%d", total, online)
	}
}

func TestSaveConfigRoundTrip(t *testing.T) {
	db := testDB(t)
	site := model.Site{Domain: "cfg.example", Type: "proxy"}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	s := New(db, bus.New(), nil)
	cfg := model.SiteCheckConfig{
		Enabled: true, ExpectedStatus: []int{200, 301},
		Headers:      map[string]string{"Authorization": "Bearer x"},
		AlertEnabled: true, AlertStatusCodes: []int{502, 503}, AlertFailureThreshold: 2,
	}
	if err := s.SaveConfig(site.ID, cfg); err != nil {
		t.Fatal(err)
	}
	var row model.SiteCheckConfig
	if err := db.First(&row, "site_id = ?", site.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(row.ExpectedStatus) != 2 || row.ExpectedStatus[0] != 200 || row.ExpectedStatus[1] != 301 {
		t.Fatalf("expected_status 应以 JSON 往返，实际 %v", row.ExpectedStatus)
	}
	if row.Headers["Authorization"] != "Bearer x" {
		t.Fatalf("headers 应以 JSON 往返，实际 %v", row.Headers)
	}
	view := s.ConfigFor(site)
	if !view.Effective.Enabled || len(view.Effective.ExpectedStatus) != 2 {
		t.Fatalf("配置视图应读取到已保存值，实际 %+v", view.Effective)
	}
}

// 保存探测配置不改站点状态：已确认的故障不应因为保存动作再发一次通知。
func TestSaveConfigKeepsAlertState(t *testing.T) {
	db := testDB(t)
	site := model.Site{Domain: "keep.example", Type: "proxy"}
	if err := db.Create(&site).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SiteCheckState{
		SiteID: site.ID, LastStatus: StatusOffline, ConsecutiveFailures: 2, FailureNotified: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	s := New(db, bus.New(), nil)
	if err := s.SaveConfig(site.ID, model.SiteCheckConfig{
		Enabled: true, IntervalSec: 120, AlertEnabled: true, AlertFailureThreshold: 2, AlertRecoveryEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	var st model.SiteCheckState
	if err := db.First(&st, "site_id = ?", site.ID).Error; err != nil {
		t.Fatalf("保存配置不应清空告警状态: %v", err)
	}
	if !st.FailureNotified {
		t.Fatalf("已通知标记应保留: %+v", st)
	}
}

func TestNormalizeConfigRejectsUnsafeValues(t *testing.T) {
	cfg := model.SiteCheckConfig{Method: "POST", Path: "health"}
	if err := NormalizeConfig(&cfg); err == nil {
		t.Fatal("POST 应被拒绝")
	}
	cfg = model.SiteCheckConfig{Method: "GET", Path: "health", Headers: map[string]string{"Host": "evil"}}
	if err := NormalizeConfig(&cfg); err == nil {
		t.Fatal("自定义 Host 应被拒绝")
	}
	cfg = model.SiteCheckConfig{Method: "GET", Path: "health", TargetURL: "ftp://example.com/x"}
	if err := NormalizeConfig(&cfg); err == nil {
		t.Fatal("非 http(s) 目标应被拒绝")
	}
	cfg = model.SiteCheckConfig{Method: "GET", Path: "health", ExpectedStatus: []int{200, 200, 302}}
	if err := NormalizeConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.ExpectedStatus) != 2 || cfg.ExpectedStatus[0] != 200 || cfg.ExpectedStatus[1] != 302 {
		t.Fatalf("期望状态码应去重排序，实际 %v", cfg.ExpectedStatus)
	}
	if cfg.Path != "/health" {
		t.Fatalf("路径应补齐前导斜杠，实际 %q", cfg.Path)
	}
}
