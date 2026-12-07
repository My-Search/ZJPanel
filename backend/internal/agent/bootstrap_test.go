package agent

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

func newTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SshHost{}, &model.AgentBootstrap{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// 引导 token 落库：面板重启（内存 boot 表清空）后，用户手里的安装命令
// 在有效期内仍然可用，而不是立刻变成 invalid token。
func TestBootstrapTokenSurvivesRestart(t *testing.T) {
	db := newTestDB(t)
	h := model.SshHost{Name: "win", AgentStatus: "pending"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}

	first := New(nil, db, nil, nil, nil)
	tok := first.IssueBootstrap(h.ID)

	// 模拟面板重启：新的 Service 内存表为空，只能靠落库记录解析。
	second := New(nil, db, nil, nil, nil)
	hostID, bootstrap, ok := second.ResolveToken(tok)
	if !ok || !bootstrap || hostID != h.ID {
		t.Fatalf("重启后引导 token 应仍可解析: ok=%v bootstrap=%v host=%d want=%d", ok, bootstrap, hostID, h.ID)
	}
}

// 幂等重装：安装脚本每次都会把 bootstrap token 写进目标机 config，
// 所以有效期内重复执行同一条命令必须还能连上（早期「用一次即删」会让
// 重装后 Agent 拿着死 token 永久离线）。
func TestBootstrapTokenReusableWithinTTL(t *testing.T) {
	db := newTestDB(t)
	h := model.SshHost{Name: "win"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	s := New(nil, db, nil, nil, nil)
	tok := s.IssueBootstrap(h.ID)

	// 第一次回连（服务端签发长期 token，但不删引导记录）。
	first := New(nil, db, nil, nil, nil)
	if _, boot, ok := first.ResolveToken(tok); !ok || !boot {
		t.Fatal("首次回连应能解析引导 token")
	}
	// 重跑安装命令 → Agent 重新用同一个 bootstrap token 回连，仍须可用。
	second := New(nil, db, nil, nil, nil)
	hostID, boot, ok := second.ResolveToken(tok)
	if !ok || !boot || hostID != h.ID {
		t.Fatalf("有效期内重装应可再次换取凭据: ok=%v boot=%v host=%d", ok, boot, hostID)
	}
}

// 卸载后残留的引导 token 必须失效，否则卸载的机器能被重放重新上线。
func TestBootstrapTokenClearedOnUninstall(t *testing.T) {
	db := newTestDB(t)
	h := model.SshHost{Name: "win", AgentStatus: "online"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	s := New(nil, db, nil, nil, nil)
	tok := s.IssueBootstrap(h.ID)
	s.MarkUninstalled(h.ID)

	if _, _, ok := New(nil, db, nil, nil, nil).ResolveToken(tok); ok {
		t.Fatal("卸载后引导 token 不应再能解析")
	}
}

// 过期记录不再被接受。
func TestBootstrapTokenExpires(t *testing.T) {
	db := newTestDB(t)
	h := model.SshHost{Name: "win"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	tok := "expired-token-value"
	if err := db.Create(&model.AgentBootstrap{
		TokenHash: hashToken(tok), HostID: h.ID, ExpiresAt: time.Now().Add(-time.Minute),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, ok := New(nil, db, nil, nil, nil).ResolveToken(tok); ok {
		t.Fatal("过期引导 token 不应被接受")
	}
}

// 命令安装建的记录 claimed=false；Agent 首次 hello 后必须自动认领，
// 否则 Linux/Windows/macOS 三平台都会永远停在「待认领」。
func TestHelloAutoClaims(t *testing.T) {
	db := newTestDB(t)
	h := model.SshHost{Name: "待认领主机", AgentStatus: "pending", Claimed: false}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	s := New(nil, db, nil, nil, nil)
	upd := s.helloUpdates(h.ID, map[string]any{
		"version": "1.5.0", "proto": Proto, "hostname": "win-box",
		"os": "windows", "arch": "amd64", "agentId": "aid-1", "caps": []any{"metrics", "transfer"},
	}, "203.0.113.9", time.Now())

	if got, ok := upd["claimed"].(bool); !ok || !got {
		t.Fatalf("hello 应把 claimed 置真，实际 %+v", upd["claimed"])
	}
	if err := db.Model(&model.SshHost{}).Where("id = ?", h.ID).Updates(upd).Error; err != nil {
		t.Fatal(err)
	}
	var got model.SshHost
	if err := db.First(&got, h.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !got.Claimed {
		t.Fatal("回连后主机应已认领")
	}
	// 占位名要换成真实主机名
	if got.Name != "win-box" {
		t.Fatalf("待认领主机的名字应被主机名替换，实际 %q", got.Name)
	}
	if got.AgentStatus != "online" || got.OS != "windows" {
		t.Fatalf("hello 应写入在线状态与平台，实际 %+v", got)
	}
}

// 用户自己命名的记录不应被 Agent 主机名覆盖。
func TestHelloKeepsCustomName(t *testing.T) {
	db := newTestDB(t)
	h := model.SshHost{Name: "我的服务器", AgentStatus: "pending"}
	if err := db.Create(&h).Error; err != nil {
		t.Fatal(err)
	}
	s := New(nil, db, nil, nil, nil)
	upd := s.helloUpdates(h.ID, map[string]any{"version": "1.5.0", "proto": Proto, "hostname": "win-box"}, "", time.Now())
	if _, ok := upd["name"]; ok {
		t.Fatalf("自定义名字不应被覆盖: %+v", upd["name"])
	}
}
