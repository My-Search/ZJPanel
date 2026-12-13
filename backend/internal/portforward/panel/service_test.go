package panel

import (
	"context"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/portforward"
)

type fakeBackend struct{}

func (fakeBackend) Apply(context.Context, int64, []portforward.Spec, bool) (portforward.Status, error) {
	return portforward.Status{Status: portforward.StatusActive}, nil
}

func (fakeBackend) Status(context.Context) (portforward.Status, error) {
	return portforward.Status{Status: portforward.StatusActive}, nil
}

// TestCreateDisabledMappingStaysDisabled 覆盖「创建即停用」：
// model.PortForward.Enabled 带 default:true，GORM 会省略 bool 零值，
// 如果不显式回写，用户关着开关保存的映射实际会被存成启用。
func TestCreateDisabledMappingStaysDisabled(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.SshHost{}, &model.PortForward{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	host := model.SshHost{Name: "host", Host: "203.0.113.9"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatalf("create host: %v", err)
	}

	svc := New(db, nil, func(uint, bool) (portforward.Backend, error) { return fakeBackend{}, nil }, nil, 9000)
	disabled := false
	item, err := svc.Create(context.Background(), host.ID, CreateRequest{
		Name: "preview", Enabled: &disabled,
		ListenAddr: "0.0.0.0", ListenPort: 9900, Protocol: "tcp",
		TargetAddr: "127.0.0.1", TargetPort: 8080,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if item.Enabled {
		t.Fatal("返回的映射应为停用状态")
	}
	var row model.PortForward
	if err := db.First(&row, item.ID).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if row.Enabled {
		t.Fatal("停用状态的映射被存成了启用：GORM default:true 零值省略没有兜住")
	}
}
