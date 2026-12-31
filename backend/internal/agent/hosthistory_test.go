package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"zjpanel/backend/internal/model"
)

func TestMetricsPruneBatches(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.HostMetricSample{}); err != nil {
		t.Fatal(err)
	}
	for _, idx := range []string{"idx_host_metric_time", "idx_host_metric_expiry"} {
		if !db.Migrator().HasIndex(&model.HostMetricSample{}, idx) {
			t.Fatalf("缺少索引 %s", idx)
		}
	}
	cut := time.Now().UTC().Truncate(time.Second)
	rows := make([]model.HostMetricSample, 1005)
	for i := range rows {
		rows[i] = model.HostMetricSample{HostID: uint(i%3 + 1), Time: cut.Add(time.Duration(i-1003) * time.Second)}
	}
	if err := db.CreateInBatches(&rows, 50).Error; err != nil {
		t.Fatal(err)
	}
	// 用实际的批删 SQL 检查查询计划，索引存在但没有命中同样属于回归。
	stmt := deleteExpiredSamples(db.Session(&gorm.Session{DryRun: true}), cut, 500).Statement
	var plan []struct{ Detail string }
	if err := db.Raw("EXPLAIN QUERY PLAN "+stmt.SQL.String(), stmt.Vars...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	indexed := false
	for _, step := range plan {
		if strings.Contains(step.Detail, "SEARCH") && strings.Contains(step.Detail, "idx_host_metric_expiry") {
			indexed = true
		}
	}
	if !indexed {
		t.Fatalf("批删未按时间索引检索: %v", plan)
	}
	s := &Service{db: db}
	if err := s.pruneMetrics(t.Context(), cut); err != nil {
		t.Fatal(err)
	}
	var left []model.HostMetricSample
	if err := db.Order("time").Find(&left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || !left[0].Time.Equal(cut) {
		t.Fatalf("保留期边界不符: %v", left)
	}
}
