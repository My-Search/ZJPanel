package cleanup

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

func TestAuditCleanerRemovesExpiredOnly(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	if err := db.AutoMigrate(&model.AuditLog{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	now := time.Now()
	old := model.AuditLog{Time: now.AddDate(0, 0, -100), Action: "old"}
	recent := model.AuditLog{Time: now.AddDate(0, 0, -10), Action: "recent"}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&recent).Error; err != nil {
		t.Fatal(err)
	}

	n, err := NewAuditCleaner(db, 90).Cleanup(now)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("删除条数 = %d，期望 1", n)
	}
	var cnt int64
	db.Model(&model.AuditLog{}).Where("id = ?", recent.ID).Count(&cnt)
	if cnt != 1 {
		t.Fatal("保留期内的审计日志不应被删除")
	}
}
