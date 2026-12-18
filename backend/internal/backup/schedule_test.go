package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// testScheduleDB 内存库：只迁移 Setting 表。
func testScheduleDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:backup_schedule?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取 sql.DB 失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return db
}

// fakeSched 记录调度的 Scheduler 假实现。
type fakeSched struct {
	adds    []string
	removed []any
}

func (f *fakeSched) AddFunc(spec string, fn func()) any {
	f.adds = append(f.adds, spec)
	return len(f.adds)
}
func (f *fakeSched) RemoveByID(id any) { f.removed = append(f.removed, id) }
func (f *fakeSched) NextByID(id any) time.Time {
	if id == nil {
		return time.Time{}
	}
	return time.Now().Add(time.Hour)
}

// TestSaveScheduleValidationAndReschedule 保存校验 + 调度重排 + 持久化回读。
func TestSaveScheduleValidationAndReschedule(t *testing.T) {
	s := New(testConfig(t.TempDir()), testScheduleDB(t), nil, nil, nil)

	// 非法 cron 被拒绝。
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: true, Cron: "every day"}); err == nil {
		t.Fatal("非法 cron 应被拒绝")
	}

	// 启用：注册一条调度。
	fs := &fakeSched{}
	s.StartScheduler(fs)
	v, err := s.SaveSchedule(ScheduleConfig{Enabled: true, Cron: "*/5 * * * *", Items: []string{ItemCerts}, Keep: 3})
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if len(fs.adds) != 1 || fs.adds[0] != "*/5 * * * *" {
		t.Fatalf("应注册一条调度，实际 adds=%v", fs.adds)
	}
	if v.NextRun.IsZero() {
		t.Fatal("启用状态应返回下次执行时间")
	}

	// 重新保存（改为禁用）：旧条目被移除，不新增。
	v, err = s.SaveSchedule(ScheduleConfig{Enabled: false, Cron: "0 4 * * *", Keep: 3})
	if err != nil {
		t.Fatalf("二次保存失败: %v", err)
	}
	if len(fs.adds) != 1 || len(fs.removed) != 1 {
		t.Fatalf("禁用应只移除旧条目: adds=%v removed=%v", fs.adds, fs.removed)
	}
	if !v.NextRun.IsZero() {
		t.Fatal("禁用状态不应有下次执行时间")
	}

	// 持久化回读：cron/items/keep 与保存值一致，未启用时回默认值。
	got := s.loadSchedule()
	if got.Cron != "0 4 * * *" || got.Keep != 3 {
		t.Fatalf("配置未按保存值回读: %+v", got)
	}

	// 未注入调度器时保存仍生效（仅不调度）。
	s2 := New(testConfig(t.TempDir()), testScheduleDB(t), nil, nil, nil)
	if _, err := s2.SaveSchedule(ScheduleConfig{Enabled: true, Cron: "0 3 * * *", Keep: 3}); err != nil {
		t.Fatalf("无调度器时保存失败: %v", err)
	}
	if s2.ScheduleView().Enabled != true {
		t.Fatal("配置未生效")
	}
}

// TestScheduleDefaults 默认配置：未保存过时每天 03:00 + 全选 + 本地保留 10 + 云端保留 2。
func TestScheduleDefaults(t *testing.T) {
	s := New(testConfig(t.TempDir()), testScheduleDB(t), nil, nil, nil)
	v := s.loadSchedule()
	if v.Cron != defaultScheduleCron || v.Keep != defaultScheduleKeep || len(v.Items) != len(AllItems) {
		t.Fatalf("默认配置异常: %+v", v)
	}
	if got := s.RemoteKeep(); got != defaultRemoteKeep {
		t.Fatalf("云端保留默认值异常: %d", got)
	}
}

// TestSaveScheduleRejectsLocalZeroWithoutUpload 本地保留 0 份必须配合自动上传。
func TestSaveScheduleRejectsLocalZeroWithoutUpload(t *testing.T) {
	s := New(testConfig(t.TempDir()), testScheduleDB(t), nil, nil, nil)
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: true, Cron: "0 3 * * *", Keep: 0, UploadRemote: false}); err == nil {
		t.Fatal("keep=0 且未开启自动上传应被拒绝")
	}
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: true, Cron: "0 3 * * *", Keep: 0, UploadRemote: true}); err != nil {
		t.Fatalf("keep=0 且开启自动上传应放行: %v", err)
	}
}

// TestRemoteKeepDefaultAndMigration 云端保留份数：默认 2；旧 schedule.remoteKeep>0 自动迁移；
// 新语义云端最少 1 份（旧显式 0 收敛为 1，保存 0 被拒绝），未带份数保存时沿用旧值。
func TestRemoteKeepDefaultAndMigration(t *testing.T) {
	db := testScheduleDB(t)
	s := New(testConfig(t.TempDir()), db, nil, nil, nil)
	// testScheduleDB 的名字是共享内存库，先清掉其它用例可能留下的配置。
	db.Where("key IN ?", []string{settingScheduleKey, settingRemoteKey}).Delete(&model.Setting{})

	if got := s.RemoteKeep(); got != defaultRemoteKeep {
		t.Fatalf("默认云端保留份数应为 %d，实际 %d", defaultRemoteKeep, got)
	}
	if v := s.RemoteConfigView(); v.RemoteKeep == nil || *v.RemoteKeep != defaultRemoteKeep {
		t.Fatalf("前端视图未回传生效值: %+v", v.RemoteKeep)
	}

	// 旧版本只把值存在 schedule.remoteKeep：读取时兼容为 5。
	legacy := `{"cron":"0 3 * * *","keep":10,"remoteKeep":5}`
	if err := db.Save(&model.Setting{Key: settingScheduleKey, Value: legacy}).Error; err != nil {
		t.Fatal(err)
	}
	if got := s.RemoteKeep(); got != 5 {
		t.Fatalf("旧 schedule.remoteKeep 未生效: %d", got)
	}

	// 启动迁移把 >0 的旧值写入远程配置，后续 schedule 重写不再丢值。
	raw := `{"kind":"webdav","url":"https://dav.example.com","remoteDir":"backup"}`
	if err := db.Save(&model.Setting{Key: settingRemoteKey, Value: raw}).Error; err != nil {
		t.Fatal(err)
	}
	s.MigrateLegacyRemoteKeep()
	var v model.Setting
	if err := db.Where("key = ?", settingRemoteKey).First(&v).Error; err != nil {
		t.Fatal(err)
	}
	var rc RemoteConfig
	if err := json.Unmarshal([]byte(v.Value), &rc); err != nil || rc.RemoteKeep == nil || *rc.RemoteKeep != 5 {
		t.Fatalf("迁移未写入 remoteKeep: %+v err=%v", rc, err)
	}
	if err := db.Save(&model.Setting{Key: settingScheduleKey, Value: `{"cron":"0 4 * * *","keep":10}`}).Error; err != nil {
		t.Fatal(err)
	}
	if got := s.RemoteKeep(); got != 5 {
		t.Fatalf("迁移后旧字段丢失: %d", got)
	}

	// 保存远程配置但请求没带份数时，沿用已保存的生效值 5（不能被默认值覆盖）。
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://dav.example.com"}); err != nil {
		t.Fatal(err)
	}
	var saved model.Setting
	if err := db.Where("key = ?", settingRemoteKey).First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(saved.Value), &rc); err != nil {
		t.Fatal(err)
	}
	if rc.RemoteKeep == nil || *rc.RemoteKeep != 5 || s.RemoteKeep() != 5 {
		t.Fatalf("保存远程配置未沿用已有份数: %+v effective=%d", rc.RemoteKeep, s.RemoteKeep())
	}

	// 旧版本显式 0（「不清理」）已废弃：按新语义收敛为最小值 1，不再无限保留。
	zero := 0
	rc.RemoteKeep = &zero
	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&model.Setting{Key: settingRemoteKey, Value: string(b)}).Error; err != nil {
		t.Fatal(err)
	}
	if got := s.RemoteKeep(); got != 1 {
		t.Fatalf("旧显式 0 应收敛为 1，实际 %d", got)
	}
	if v := s.RemoteConfigView(); v.RemoteKeep == nil || *v.RemoteKeep != 1 {
		t.Fatalf("前端视图未回传收敛后的值: %+v", v.RemoteKeep)
	}

	// 新保存请求显式传 0（<1）必须被拒绝。
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://dav.example.com", RemoteKeep: &zero}); err == nil {
		t.Fatal("云端保留份数 0 应被拒绝")
	}
	// 显式 1 合法并落库；超过上限收敛到 999。
	one := 1
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://dav.example.com", RemoteKeep: &one}); err != nil {
		t.Fatalf("云端保留 1 份应允许: %v", err)
	}
	if got := s.RemoteKeep(); got != 1 {
		t.Fatalf("保存 1 份后生效值异常: %d", got)
	}
	big := 10000
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://dav.example.com", RemoteKeep: &big}); err != nil {
		t.Fatal(err)
	}
	if got := s.RemoteKeep(); got != 999 {
		t.Fatalf("超上限应收敛到 999，实际 %d", got)
	}
}

// TestPruneRemoteNames 云端清理：字典序倒序保留最近 keep 份，忽略非备份对象；keep=0 清空。
func TestPruneRemoteNames(t *testing.T) {
	names := []string{
		"zjpanel-backup-20260101-000000.tar.gz",
		"zjpanel-backup-20260103-000000.tar.gz.enc",
		"zjpanel-backup-20260104-000000.tar.gz.enc",
		"zjpanel-backup-20260102-000000.tar.gz",
		"other-file.tar.gz",
	}
	var deleted []string
	del := func(n string) error { deleted = append(deleted, n); return nil }

	if got := pruneRemoteNames(del, names, 2); got != 2 || len(deleted) != 2 {
		t.Fatalf("keep=2 应清理 2 个，实际 removed=%d deleted=%v", got, deleted)
	}
	// 保留最新的两份（0104/0103），最旧的 0101/0102 被删，other-file 不动。
	for _, n := range deleted {
		if n == "zjpanel-backup-20260104-000000.tar.gz.enc" || n == "zjpanel-backup-20260103-000000.tar.gz.enc" || n == "other-file.tar.gz" {
			t.Fatalf("不应删除 %s: %v", n, deleted)
		}
	}
	if len(deleted) != 2 || deleted[0] != "zjpanel-backup-20260102-000000.tar.gz" || deleted[1] != "zjpanel-backup-20260101-000000.tar.gz" {
		t.Fatalf("删除顺序异常: %v", deleted)
	}

	deleted = nil
	if got := pruneRemoteNames(del, names, 0); got != 4 {
		t.Fatalf("keep=0 应清空全部备份对象，实际 removed=%d", got)
	}
	if got := pruneRemoteNames(del, names, 99); got != 0 || len(deleted) != 4 {
		t.Fatalf("keep 大于数量时不删除，实际 removed=%d deleted=%v", got, deleted)
	}
}

// TestPruneKeepRetention 保留清理：只动 zjpanel-backup-*，最近 keep 份与临时包不碰。
func TestPruneKeepRetention(t *testing.T) {
	data := t.TempDir()
	s := New(testConfig(data), nil, nil, nil, nil)

	// 造 5 个假备份（不同 mtime，倒序可控）+ 1 个恢复临时包 + 1 个外来文件。
	mk := func(name string, age time.Duration) {
		p := filepath.Join(data, "backups", name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		st := time.Now().Add(-age)
		if err := os.Chtimes(p, st, st); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(data, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		mk("zjpanel-backup-2026010"+string(rune('1'+i))+"-000000.tar.gz", time.Duration(5-i)*time.Hour)
	}
	mk("restore-tmp.tar.gz", time.Hour)
	mk("unrelated.txt", time.Hour)

	if n := s.pruneKeep(3); n != 2 {
		t.Fatalf("应清理 2 个旧备份，实际 %d", n)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	remain := map[string]bool{}
	for _, rec := range list {
		remain[rec.Name] = true
	}
	if len(remain) != 4 { // 最新的 3 份备份 + restore 临时包
		t.Fatalf("剩余文件数异常: %v", remain)
	}
	// 保留最新的 3 份（mtime 新的在前），最旧的 2 份被清理。
	for _, name := range []string{
		"zjpanel-backup-20260105-000000.tar.gz",
		"zjpanel-backup-20260104-000000.tar.gz",
		"zjpanel-backup-20260103-000000.tar.gz",
		"restore-tmp.tar.gz",
	} {
		if !remain[name] {
			t.Fatalf("%s 不应被清理: %v", name, remain)
		}
	}
	for _, name := range []string{
		"zjpanel-backup-20260101-000000.tar.gz",
		"zjpanel-backup-20260102-000000.tar.gz",
	} {
		if remain[name] {
			t.Fatalf("%s 应被清理: %v", name, remain)
		}
	}
}
