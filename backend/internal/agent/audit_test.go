package agent

import (
	"errors"
	"testing"
	"zjpanel/backend/internal/agentproto"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/ws"
)

func TestDefenseCheckPersistAndReload(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:defensecheck?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.SshHost{}, &model.DefenseCheck{}, &model.DefenseEvent{}); err != nil {
		t.Fatal(err)
	}

	s := &Service{db: db, events: map[uint][]Event{}, hub: ws.NewHub()}
	host := model.SshHost{ID: 7}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	payload := agentproto.AuditResult{State: "complete", Findings: []agentproto.Finding{{ID: "ssh.root", Risk: "warn"}}}
	if err := s.saveCheck(host, "ssh", payload, nil); err != nil {
		t.Fatal(err)
	}
	got := s.LatestChecks(7)["ssh"]
	if !got.OK || got.Kind != "ssh" || got.CheckedAt.IsZero() {
		t.Fatalf("首次保存结果不对: %+v", got)
	}
	m, ok := got.Result.(map[string]any)
	if !ok || m["findings"] == nil {
		t.Fatalf("结果 JSON 未还原: %#v", got.Result)
	}

	// 历史只追加，最新结果取最近一次。
	if err := s.saveCheck(host, "ssh", agentproto.AuditResult{}, errors.New("connection refused")); err != nil {
		t.Fatal(err)
	}
	var count int64
	db.Model(&model.DefenseCheck{}).Where("host_id = ? AND kind = ?", 7, "ssh").Count(&count)
	if count != 2 {
		t.Fatalf("检查历史记录数=%d，期望 2", count)
	}
	got = s.LatestChecks(7)["ssh"]
	if got.OK || got.Error != "connection refused" {
		t.Fatalf("失败结果未覆盖: %+v", got)
	}

	// 其他主机不串数据。
	if _, ok := s.LatestChecks(8)["ssh"]; ok {
		t.Fatal("不应读到其他主机的检查结果")
	}
}

func TestAuditKindsCoverCommands(t *testing.T) {
	if len(AuditKinds) != len(AuditCommands) {
		t.Fatalf("AuditKinds=%d, AuditCommands=%d", len(AuditKinds), len(AuditCommands))
	}
	for _, kind := range AuditKinds {
		if AuditCommands[kind] == "" {
			t.Fatalf("检查类型 %s 没有对应 Agent 指令", kind)
		}
	}
}
