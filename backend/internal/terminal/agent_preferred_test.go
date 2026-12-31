package terminal

import (
	"errors"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

type fakeAgentShell struct {
	online  bool
	support bool
	openErr error

	mu        sync.Mutex
	openCalls int
}

func (f *fakeAgentShell) Online(uint) bool                         { return f.online }
func (f *fakeAgentShell) Supports(uint, string) bool               { return f.support }
func (f *fakeAgentShell) ShellInput(uint, string, []byte) error    { return nil }
func (f *fakeAgentShell) ShellResize(uint, string, int, int) error { return nil }
func (f *fakeAgentShell) CloseShell(uint, string)                  {}
func (f *fakeAgentShell) OpenShell(hostID uint, id string, cols, rows int, onOutput func([]byte), onExit func(int, string)) error {
	f.mu.Lock()
	f.openCalls++
	f.mu.Unlock()
	if f.openErr != nil {
		return f.openErr
	}
	return nil
}

func newPreferredTestManager(t *testing.T) (*Manager, *fakeAgentShell, model.SshHost) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SshHost{}); err != nil {
		t.Fatal(err)
	}
	box := pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	m := NewManager(db, box)
	fake := &fakeAgentShell{online: true, support: true}
	m.SetAgentShell(fake)
	// 故意把 SSH 端口指到未监听的 127.0.0.1:1，确保回退 SSH 时能快速以 connection refused 返回
	host := model.SshHost{
		Name: "h1", Host: "127.0.0.1", Port: 1, Username: "root", AuthType: "password", AgentStatus: "online",
		PasswordEnc: box.SealCtx(pkg.CtxSSHPassword, "pw"),
	}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	return m, fake, host
}

func TestCreatePreferredUsesAgentWhenOnline(t *testing.T) {
	m, fake, host := newPreferredTestManager(t)
	sess, err := m.CreatePreferred(host.ID)
	if err != nil {
		t.Fatalf("Agent 在线时应走 Agent 成功: %v", err)
	}
	defer sess.Close()
	if sess.Info()["kind"] != "agent" {
		t.Fatalf("会话 kind 应为 agent，实际 %v", sess.Info()["kind"])
	}
	if fake.openCalls != 1 {
		t.Fatalf("OpenShell 应调用 1 次，实际 %d", fake.openCalls)
	}
}

func TestCreatePreferredFallsBackSSHWhenAgentOffline(t *testing.T) {
	m, fake, host := newPreferredTestManager(t)
	fake.online = false
	_, err := m.CreatePreferred(host.ID)
	// SSH 端口 1 不可达 → 返回 SSH 连接错误（而非 Agent 会话），且未调用 OpenShell
	if err == nil {
		t.Fatal("SSH 不可达且 Agent 离线时应返回 SSH 错误")
	}
	if fake.openCalls != 0 {
		t.Fatalf("Agent 离线时不应调用 OpenShell，实际 %d", fake.openCalls)
	}
}

func TestCreatePreferredFallsBackSSHWhenAgentOpenFails(t *testing.T) {
	m, fake, host := newPreferredTestManager(t)
	fake.openErr = errors.New("agent shell_open rejected")
	_, err := m.CreatePreferred(host.ID)
	if err == nil {
		t.Fatal("SSH 不可达时应返回回退 SSH 的连接错误")
	}
	if fake.openCalls != 1 {
		t.Fatalf("OpenShell 尝试 1 次后回退 SSH，实际 %d", fake.openCalls)
	}
}
