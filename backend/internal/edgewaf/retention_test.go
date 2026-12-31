package edgewaf

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

func TestPurgeLogsAndCleaner(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	mainDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := mainDB.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := mainDB.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.AddDate(0, 0, -8)
	recent := now.AddDate(0, 0, -5)
	seed := func() {
		if err := store.db.Create(&Event{ID: "old", Site: "a.example.com", Time: old, Outcome: "blocked"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.db.Create(&Event{ID: "recent", Site: "a.example.com", Time: recent, Outcome: "blocked"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.db.Create(&minute{Site: "a.example.com", At: old.Truncate(time.Minute).Unix(), Checks: 1}).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.db.Create(&minute{Site: "a.example.com", At: recent.Truncate(time.Minute).Unix(), Checks: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	count := func() (events, minutes int64) {
		store.db.Model(&Event{}).Count(&events)
		store.db.Model(&minute{}).Count(&minutes)
		return
	}
	seed()
	n, err := LogCleaner(store, mainDB).Cleanup(now)
	if err != nil || n != 2 {
		t.Fatalf("默认 7 天应清理 1 条事件 + 1 条分钟计数, n=%d err=%v", n, err)
	}
	if events, minutes := count(); events != 1 || minutes != 1 {
		t.Fatalf("近期记录应保留，剩余 events=%d minutes=%d", events, minutes)
	}
	if err := mainDB.Save(&model.Setting{Key: "logs.retention_days", Value: "30"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Create(&Event{ID: "old2", Site: "a.example.com", Time: old, Outcome: "blocked"}).Error; err != nil {
		t.Fatal(err)
	}
	n, err = LogCleaner(store, mainDB).Cleanup(now)
	if err != nil || n != 0 {
		t.Fatalf("保留 30 天时不应清理 8 天前记录, n=%d err=%v", n, err)
	}
	if events, _ := count(); events != 2 {
		t.Fatalf("配置 30 天后应保留 2 条事件，实际 %d", events)
	}
}
