package waf

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// testWafDB 内存库（:memory: 每个连接是独立库，限单连接保证迁移与读写都在同一连接上）。
func testWafDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.WafHit{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	return db
}

func newTestService(t *testing.T) (*Service, *[]BanRequest) {
	t.Helper()
	s := New(&pkg.Config{DataDir: t.TempDir()}, nil, testWafDB(t))
	st := defaultSettings()
	st.Enabled = true
	st.BlockMode = ActionBlock
	s.settings = st
	s.rules = builtinRules()
	s.engine.Rebuild(s.rules, st.BlockMode)
	s.setExempt(st.Exempt)
	bans := &[]BanRequest{}
	s.SetBanFunc(func(reqs []BanRequest) (int, error) {
		*bans = append(*bans, reqs...)
		return len(reqs), nil
	})
	t.Cleanup(s.Close) // 关闭命中日志句柄，否则 Windows 上临时目录无法清理
	return s, bans
}

func entry(ip, path string, at time.Time) logmap.Entry {
	return logmap.Entry{IP: ip, Site: "a.example.com", Method: "GET", Path: path, UA: "Mozilla/5.0", Status: 200, Time: at}
}

// 内置规则由三个独立秒次的高置信请求确认，同一请求的多条信号不算重复访问。
func confirmedEntries(s *Service, q logmap.Entry) {
	for i := range evidenceRequired {
		e := q
		e.Time = q.Time.Add(time.Duration(i) * time.Second)
		s.handle(e)
	}
}

func TestServiceRecordAndBan(t *testing.T) {
	s, bans := newTestService(t)
	now := time.Now()
	confirmedEntries(s, entry("203.0.113.9", `/search?q=1%27%20OR%201%3D1--`, now))

	hits := s.Hits(HitFilter{Limit: 10})
	if len(hits) != 2 || hits[0].RuleID != "sqli" || hits[0].Outcome != "pending" || hits[1].Count != 2 {
		t.Fatalf("应分别保留前两次合并证据和达标的 SQLi 事件: %+v", hits)
	}
	s.flushBans()
	if len(*bans) != 1 || (*bans)[0].Minutes != 10 {
		t.Fatalf("首次封禁应为 10 分钟，实际 %+v", *bans)
	}

	// 封禁期内再次作恶不升级阶梯
	s.handle(entry("203.0.113.9", `/search?q=1%27%20OR%201%3D1--`, now.Add(2*time.Minute)))
	s.flushBans()
	if len(*bans) != 1 {
		t.Fatalf("封禁期内不应重复下发，实际 %+v", *bans)
	}

	// 封禁到期后累犯，阶梯升到 60 分钟
	s.mu.Lock()
	s.banned["203.0.113.9"] = now.Add(-time.Minute)
	s.mu.Unlock()
	confirmedEntries(s, entry("203.0.113.9", `/api?id=1%20UNION%20SELECT%20a,b%20FROM%20users`, now.Add(20*time.Minute)))
	s.flushBans()
	if len(*bans) != 2 || (*bans)[1].Minutes != 60 {
		t.Fatalf("累犯第二次应为 60 分钟，实际 %+v", *bans)
	}
}

func TestServiceDedupeAndExempt(t *testing.T) {
	s, bans := newTestService(t)
	now := time.Now()
	s.handle(entry("198.51.100.7", `/x?q=%3Cscript%3Ealert(1)%3C/script%3E`, now))
	s.handle(entry("198.51.100.7", `/x?q=%3Cscript%3Ealert(1)%3C/script%3E`, now.Add(5*time.Second)))

	hits := s.Hits(HitFilter{Limit: 10})
	if len(hits) != 1 {
		t.Fatalf("同 IP 同规则窗口内应合并为 1 条，实际 %d", len(hits))
	}
	if hits[0].Count != 2 {
		t.Fatalf("合并后次数应为 2，实际 %d", hits[0].Count)
	}
	s.flushBans()
	if len(*bans) != 0 {
		t.Fatal("两次命中不应封禁")
	}
	s.handle(entry("198.51.100.7", `/x?q=%3Cscript%3Ealert(1)%3C/script%3E`, now.Add(6*time.Second)))
	s.flushBans()
	if len(*bans) != 1 {
		t.Fatalf("独立命中达标后应只下发一次，实际 %+v", *bans)
	}

	// 本机回环默认豁免
	s.handle(entry("127.0.0.1", `/search?q=1%27%20OR%201%3D1--`, now))
	if got := len(s.Hits(HitFilter{Limit: 10})); got != 2 {
		t.Fatalf("回环地址不应产生命中，实际 %d 条", got)
	}
}

func TestServiceDisabled(t *testing.T) {
	s, bans := newTestService(t)
	s.mu.Lock()
	s.settings.Enabled = false
	s.mu.Unlock()
	s.handle(entry("203.0.113.9", `/search?q=1%27%20OR%201%3D1--`, time.Now()))
	if len(s.Hits(HitFilter{Limit: 10})) != 0 {
		t.Fatal("关闭 WAF 后不应产生命中")
	}
	s.flushBans()
	if len(*bans) != 0 {
		t.Fatal("关闭 WAF 后不应下发封禁")
	}
}

func TestSettingsValidation(t *testing.T) {
	s, _ := newTestService(t)
	bad := s.View().Settings
	bad.Exempt = []string{"not-an-ip"}
	if err := s.SetSettings(bad); err == nil {
		t.Fatal("非法豁免项应被拒绝")
	}
	st := defaultSettings()
	st.BanLadder = []int{0, -5, 1440, 99999}
	if err := s.SetSettings(st); err != nil {
		t.Fatalf("阶梯应被归一化而不是拒绝: %v", err)
	}
}

// 自动封禁只有安全策略一份开关：关闭时命中照常记录但不进入累犯/下发。
func TestServiceAutoBanSwitch(t *testing.T) {
	s, bans := newTestService(t)
	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return false, false, 0 })
	now := time.Now()
	s.handle(entry("203.0.113.9", `/search?q=1%27%20OR%201%3D1--`, now))
	s.flushBans()
	if len(*bans) != 0 {
		t.Fatalf("自动封禁关闭时不应下发: %+v", *bans)
	}
	if got := len(s.Hits(HitFilter{Limit: 10})); got != 1 {
		t.Fatalf("命中记录仍应保留，实际 %d 条", got)
	}
	if s.Stat().AutoBan {
		t.Fatal("Stat.autoBan 应反映安全策略开关（关闭）")
	}

	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, false, 0 })
	confirmedEntries(s, entry("203.0.113.10", `/search?q=1%27%20OR%201%3D1--`, now.Add(time.Second)))
	s.flushBans()
	if len(*bans) != 1 || (*bans)[0].IP != "203.0.113.10" {
		t.Fatalf("开启后应下发封禁: %+v", *bans)
	}
	if !s.Stat().AutoBan {
		t.Fatal("Stat.autoBan 应反映安全策略开关（开启）")
	}
}

// 命中记录持久化：入库后换一个全新 Service 实例（模拟面板重启）仍能查到——重启不丢。
func TestHitPersistenceSurvivesRestart(t *testing.T) {
	cfg := &pkg.Config{DataDir: t.TempDir()}
	db := testWafDB(t)
	s := New(cfg, nil, db)
	st := defaultSettings()
	st.Enabled = true
	st.BlockMode = ActionBlock
	s.settings = st
	s.rules = builtinRules()
	s.engine.Rebuild(s.rules, st.BlockMode)
	t.Cleanup(s.Close)

	now := time.Now()
	s.handle(entry("203.0.113.9", `/search?q=1%27%20OR%201%3D1--`, now))
	s.handle(entry("203.0.113.10", `/x?q=%3Cscript%3Ealert(1)%3C/script%3E`, now.Add(time.Minute)))

	// 模拟重启：同库新建 Service，内存聚合全空
	reborn := New(cfg, nil, db)
	t.Cleanup(reborn.Close)

	hits := reborn.Hits(HitFilter{Limit: 10})
	if len(hits) != 2 {
		t.Fatalf("重启后应仍能查到 2 条命中，实际 %d", len(hits))
	}
	if hits[0].IP != "203.0.113.10" || hits[1].IP != "203.0.113.9" {
		t.Fatalf("应按时间倒序: %v", hits)
	}
	// 过滤条件仍可用
	if got := reborn.Hits(HitFilter{IP: "203.0.113.9", Limit: 10}); len(got) != 1 || got[0].RuleID != "sqli" {
		t.Fatalf("按 IP 过滤应只剩 SQLi 命中: %+v", got)
	}
	// 统计从库表聚合：总量 2，近 1 小时 2
	stats := reborn.Stat()
	if stats.Hits != 2 || stats.LastHour != 2 {
		t.Fatalf("Stat 应来自库表聚合: hits=%d lastHour=%d", stats.Hits, stats.LastHour)
	}
	if len(stats.TopIPs) == 0 {
		t.Fatalf("TopIPs 应有数据: %+v", stats.TopIPs)
	}
}

// 历史证据文件导入：升级前写在 data/waf/hits.jsonl（及滚动归档 hits.1.jsonl）里的命中，
// 首次启用持久化时一次性导入 SQLite，旧记录不丢。
func TestImportEvidenceFiles(t *testing.T) {
	dir := t.TempDir()
	wafDir := filepath.Join(dir, "waf")
	if err := os.MkdirAll(wafDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"time":"2026-11-01T10:00:00+08:00","ruleId":"sqli","ruleName":"SQL 注入","category":"sqli","severity":"high","action":"block","site":"a.example.com","ip":"203.0.113.77","path":"/old?q=1","count":3}`
	live := `{"time":"2026-11-02T11:00:00+08:00","ruleId":"xss","ruleName":"XSS","category":"xss","severity":"medium","action":"observe","site":"a.example.com","ip":"203.0.113.78","path":"/live?q=2","count":1}` + "\n" + `这不是一行JSON`
	if err := os.WriteFile(filepath.Join(wafDir, "hits.1.jsonl"), []byte(old+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wafDir, "hits.jsonl"), []byte(live+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	db := testWafDB(t)
	s := New(&pkg.Config{DataDir: dir}, nil, db)
	t.Cleanup(s.Close)
	s.importEvidence()

	hits := s.Hits(HitFilter{Limit: 10})
	if len(hits) != 2 {
		t.Fatalf("应从证据文件导入 2 条，实际 %d", len(hits))
	}
	if hits[0].IP != "203.0.113.78" || hits[0].Count != 1 {
		t.Fatalf("时间倒序应先出活档记录: %+v", hits[0])
	}
	if hits[1].IP != "203.0.113.77" || hits[1].Count != 3 {
		t.Fatalf("滚动归档记录应被导入: %+v", hits[1])
	}
	// 再导入一次不重复（仅在库空时执行）
	s.importEvidence()
	if got := len(s.Hits(HitFilter{Limit: 10})); got != 2 {
		t.Fatalf("重复导入不应产生新记录，实际 %d", got)
	}
}

// 保留期清理器：默认保留 7 天，设置页修改后按新天数生效。
func TestHitCleanerRetention(t *testing.T) {
	db := testWafDB(t)
	if err := db.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	s := New(&pkg.Config{DataDir: t.TempDir()}, nil, db)
	t.Cleanup(s.Close)
	now := time.Now()
	rows := []model.WafHit{
		{IP: "10.0.0.1", RuleID: "sqli", Time: now.Add(-8 * 24 * time.Hour), Count: 1},
		{IP: "10.0.0.2", RuleID: "sqli", Time: now.Add(-5 * 24 * time.Hour), Count: 1},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	n, err := s.HitCleaner().Cleanup(now)
	if err != nil || n != 1 {
		t.Fatalf("默认 7 天应清理 1 条 8 天前记录, n=%d err=%v", n, err)
	}
	var remain int64
	db.Model(&model.WafHit{}).Count(&remain)
	if remain != 1 {
		t.Fatalf("5 天前记录应保留，剩余 %d", remain)
	}
	// 调大保留天数后，8 天前的新记录应保留。
	old := model.WafHit{IP: "10.0.0.3", RuleID: "sqli", Time: now.Add(-8 * 24 * time.Hour), Count: 1}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&model.Setting{Key: "logs.retention_days", Value: "30"}).Error; err != nil {
		t.Fatal(err)
	}
	n, err = s.HitCleaner().Cleanup(now)
	if err != nil || n != 0 {
		t.Fatalf("保留 30 天时不应清理 8 天前记录, n=%d err=%v", n, err)
	}
	db.Model(&model.WafHit{}).Count(&remain)
	if remain != 2 {
		t.Fatalf("配置 30 天后应保留 2 条，剩余 %d", remain)
	}
}
