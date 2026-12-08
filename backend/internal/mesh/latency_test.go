package mesh

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/relay"
)

type fakeExec struct {
	online map[uint]bool
	rtt    map[uint]int64
}

func (f fakeExec) Exec(uint, string, map[string]any, time.Duration) (relay.ExecResult, error) {
	return relay.ExecResult{}, nil
}
func (f fakeExec) Online(hostID uint) bool { return f.online[hostID] }
func (f fakeExec) RTT(hostID uint) int64   { return f.rtt[hostID] }

// 跨主机转发的延迟估算 = 入口主机 RTT + 目标主机 RTT；
// 任一端离线或没有有效测量时保持 0（前端显示 —），不能拿单边值冒充整条链路。
func TestOverviewRuleLatencyUsesBothEnds(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.SshHost{}, &model.PortForward{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	a := model.SshHost{Name: "入口", MeshIP: "10.10.0.2", AgentStatus: "online"}
	b := model.SshHost{Name: "目标", MeshIP: "10.10.0.3", AgentStatus: "online"}
	c := model.SshHost{Name: "离线目标", MeshIP: "10.10.0.4", AgentStatus: "offline"}
	for _, h := range []*model.SshHost{&a, &b, &c} {
		if err := db.Create(h).Error; err != nil {
			t.Fatalf("create host: %v", err)
		}
	}

	rules := []model.PortForward{
		{HostID: a.ID, DstHostID: b.ID, Relay: true, Enabled: true, Name: "转发到在线目标",
			Protocol: "tcp", ListenAddr: "0.0.0.0", ListenPort: 9900, TargetAddr: "127.0.0.1", TargetPort: 5500},
		{HostID: a.ID, DstHostID: c.ID, Relay: true, Enabled: true, Name: "转发到离线目标",
			Protocol: "tcp", ListenAddr: "0.0.0.0", ListenPort: 9901, TargetAddr: "127.0.0.1", TargetPort: 5501},
	}
	for i := range rules {
		if err := db.Create(&rules[i]).Error; err != nil {
			t.Fatalf("create rule: %v", err)
		}
	}

	svc := New(db, fakeExec{
		online: map[uint]bool{a.ID: true, b.ID: true, c.ID: false},
		rtt:    map[uint]int64{a.ID: 12000, b.ID: 8000, c.ID: 5000},
	})
	nodes, got, _ := svc.OverviewRaw(nil)

	byID := map[uint]Node{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	if byID[a.ID].RttUs != 12000 || byID[b.ID].RttUs != 8000 {
		t.Fatalf("在线节点应带各自的 RTT：入口=%d 目标=%d", byID[a.ID].RttUs, byID[b.ID].RttUs)
	}
	if byID[c.ID].RttUs != 0 {
		t.Fatalf("离线节点不应带 RTT，实际 %d", byID[c.ID].RttUs)
	}

	for _, r := range got {
		switch r.DstHostID {
		case b.ID:
			if r.LatencyUs != 20000 {
				t.Errorf("在线两端应为 12000+8000=20000，实际 %d", r.LatencyUs)
			}
		case c.ID:
			if r.LatencyUs != 0 {
				t.Errorf("目标离线时不应估算整条链路延迟，实际 %d", r.LatencyUs)
			}
		}
	}
}
