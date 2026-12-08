package mesh

import (
	"net/netip"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// 隧道路由靠 ResolveMeshIP 按包查表，必须只命中「已开启隧道」的主机，
// 且 mesh_ip / tunnel_enabled 变更后索引能重建（否则包会发往过期的主机 ID）。
func TestResolveMeshIPIndex(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.SshHost{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := New(db, nil)

	a := model.SshHost{Name: "a", MeshIP: "10.10.0.2", TunnelEnabled: true}
	b := model.SshHost{Name: "b", MeshIP: "10.10.0.3", TunnelEnabled: false}
	for _, h := range []*model.SshHost{&a, &b} {
		if err := db.Create(h).Error; err != nil {
			t.Fatalf("create host: %v", err)
		}
	}

	if got := svc.ResolveMeshIP(netip.MustParseAddr("10.10.0.2")); got != a.ID {
		t.Errorf("开隧道的主机应命中，期望 %d 实际 %d", a.ID, got)
	}
	if got := svc.ResolveMeshIP(netip.MustParseAddr("10.10.0.3")); got != 0 {
		t.Errorf("未开隧道的主机不应命中，实际 %d", got)
	}
	if got := svc.ResolveMeshIP(netip.MustParseAddr("10.10.0.99")); got != 0 {
		t.Errorf("未分配的地址不应命中，实际 %d", got)
	}
	if got := svc.ResolveMeshIP(netip.MustParseAddr("2001:db8::1")); got != 0 {
		t.Errorf("IPv6 地址不应命中，实际 %d", got)
	}

	// 关掉 a 的隧道：索引失效重建后应立刻不再命中。
	if err := db.Model(&model.SshHost{}).Where("id = ?", a.ID).Update("tunnel_enabled", false).Error; err != nil {
		t.Fatalf("update: %v", err)
	}
	svc.ResetIndex()
	if got := svc.ResolveMeshIP(netip.MustParseAddr("10.10.0.2")); got != 0 {
		t.Errorf("关闭隧道后不应命中，实际 %d", got)
	}

	// 重新开启并换地址：新地址命中、旧地址不再命中。
	if err := db.Model(&model.SshHost{}).Where("id = ?", a.ID).
		Updates(map[string]any{"tunnel_enabled": true, "mesh_ip": "10.10.0.9"}).Error; err != nil {
		t.Fatalf("update: %v", err)
	}
	svc.ResetIndex()
	if got := svc.ResolveMeshIP(netip.MustParseAddr("10.10.0.9")); got != a.ID {
		t.Errorf("新地址应命中 %d，实际 %d", a.ID, got)
	}
	if got := svc.ResolveMeshIP(netip.MustParseAddr("10.10.0.2")); got != 0 {
		t.Errorf("旧地址不应再命中，实际 %d", got)
	}
}
