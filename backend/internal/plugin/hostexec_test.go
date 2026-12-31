package plugin

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/model"
	sdk "zjpanel/backend/sdk/plugin"
)

// fakeAgentExec 假的主机 Agent 执行通道：记录每次下发，由 startFn 决定命令如何结束。
type fakeAgentExec struct {
	mu      sync.Mutex
	online  map[uint]bool
	caps    map[uint]string
	starts  []fakeAgentStart
	cancels []string
	startFn func(f *fakeAgentExec, hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(code int, errMsg string)) error
}

type fakeAgentStart struct {
	hostID  uint
	id      string
	command string
	shell   string
	cwd     string
}

func (f *fakeAgentExec) Online(hostID uint) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.online[hostID]
}

func (f *fakeAgentExec) Supports(hostID uint, cap string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(","+f.caps[hostID]+",", ","+cap+",")
}

func (f *fakeAgentExec) StartExec(hostID uint, id, command, shell, cwd string,
	onOutput func([]byte), onExit func(code int, errMsg string)) error {
	f.mu.Lock()
	f.starts = append(f.starts, fakeAgentStart{hostID: hostID, id: id, command: command, shell: shell, cwd: cwd})
	fn := f.startFn
	f.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(f, hostID, id, command, shell, cwd, onOutput, onExit)
}

func (f *fakeAgentExec) CancelExec(hostID uint, id string) error {
	f.mu.Lock()
	f.cancels = append(f.cancels, id)
	f.mu.Unlock()
	return nil
}

func (f *fakeAgentExec) snapshot() (starts []fakeAgentStart, cancels []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeAgentStart(nil), f.starts...), append([]string(nil), f.cancels...)
}

// newHostExecCtx 构造带内存库与指定主机记录的插件上下文。
func newHostExecCtx(t *testing.T, agent agentExec, hosts ...model.SshHost) *ctxImpl {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SshHost{}); err != nil {
		t.Fatal(err)
	}
	for i := range hosts {
		if err := db.Create(&hosts[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	m := &Manager{db: db}
	if agent != nil {
		m.SetAgent(agent)
	}
	return &ctxImpl{mgr: m, id: "test"}
}

// TestSSHExecPrefersAgent 主机 Agent 在线且支持 exec 时，插件命令走 Agent 通道：
// 不拨 SSH（主机记录里的密码为空，走 SSH 必然报解密失败），输出与退出码按 Agent 结果返回。
func TestSSHExecPrefersAgent(t *testing.T) {
	host := model.SshHost{ID: 6, Name: "RackNerd", Host: "192.0.2.10", Port: 22, Username: "root", AuthType: "password", OS: "linux"}
	agent := &fakeAgentExec{online: map[uint]bool{6: true}, caps: map[uint]string{6: "exec,shell"}}
	agent.startFn = func(f *fakeAgentExec, hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(int, string)) error {
		go func() {
			onOutput([]byte("hello from agent\n"))
			onExit(0, "")
		}()
		return nil
	}
	c := newHostExecCtx(t, agent, host)

	out, code, err := c.SSHExec(6, "cd '/opt/ai-rss-hub' && bash update.sh", 30)
	if err != nil || code != 0 {
		t.Fatalf("走 Agent 通道应成功: code=%d err=%v", code, err)
	}
	if out != "hello from agent\n" {
		t.Fatalf("输出应按 Agent 返回: %q", out)
	}
	starts, cancels := agent.snapshot()
	if len(starts) != 1 {
		t.Fatalf("应只下发 1 次 Agent 执行，实际 %d", len(starts))
	}
	if starts[0].hostID != 6 || !strings.Contains(starts[0].command, "ZJ_EXEC_CMD=") ||
		!strings.Contains(starts[0].command, "bash update.sh") {
		t.Fatalf("Agent 执行命令应沿用远端包装: %+v", starts[0])
	}
	if len(cancels) != 0 {
		t.Fatalf("正常结束不应取消执行流: %v", cancels)
	}
}

// TestSSHExecFallsBackToSSH 未注入 Agent / Agent 离线 / Agent 不支持 exec 时回退 SSH 原逻辑
// （无 SSH 凭据的主机直接得到既有错误，不会去拨 Agent）。
func TestSSHExecFallsBackToSSH(t *testing.T) {
	host := model.SshHost{ID: 17, Name: "至强主机", Host: "", Port: 0, Username: "", AuthType: "none", OS: "windows"}

	cases := []struct {
		name  string
		agent agentExec
	}{
		{"未注入 Agent", nil},
		{"Agent 离线", &fakeAgentExec{online: map[uint]bool{}, caps: map[uint]string{17: "exec"}}},
		{"Agent 不支持 exec", &fakeAgentExec{online: map[uint]bool{17: true}, caps: map[uint]string{17: "shell"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newHostExecCtx(t, tc.agent, host)
			_, code, err := c.SSHExec(17, "echo hi", 10)
			if err == nil || code != -1 || !strings.Contains(err.Error(), "主机未配置 SSH 凭据") {
				t.Fatalf("应回退 SSH 并得到无凭据错误: code=%d err=%v", code, err)
			}
			if fa, ok := tc.agent.(*fakeAgentExec); ok {
				if starts, _ := fa.snapshot(); len(starts) != 0 {
					t.Fatalf("不应下发 Agent 执行: %+v", starts)
				}
			}
		})
	}
}

// TestSSHExecStreamAgentStreamsOutput Agent 流式执行：输出分块实时进 sink，
// 非零退出码透传并附带错误（与 SSH 通道 *ssh.ExitError 行为一致）。
func TestSSHExecStreamAgentStreamsOutput(t *testing.T) {
	host := model.SshHost{ID: 6, Name: "RackNerd", Host: "192.0.2.10", Port: 22, Username: "root", AuthType: "password", OS: "linux"}
	agent := &fakeAgentExec{online: map[uint]bool{6: true}, caps: map[uint]string{6: "exec"}}
	agent.startFn = func(f *fakeAgentExec, hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(int, string)) error {
		go func() {
			onOutput([]byte("line1\n"))
			onOutput([]byte("line2\n"))
			onExit(3, "")
		}()
		return nil
	}
	c := newHostExecCtx(t, agent, host)

	var got strings.Builder
	code, err := c.SSHExecStreamCtx(context.Background(), 6, "false", 30, func(b []byte) { got.Write(b) })
	if code != 3 {
		t.Fatalf("退出码应透传 3，实际 %d", code)
	}
	if err == nil || !strings.Contains(err.Error(), "退出码 3") {
		t.Fatalf("非零退出应返回错误: %v", err)
	}
	if got.String() != "line1\nline2\n" {
		t.Fatalf("sink 应收到实时输出: %q", got.String())
	}
}

// TestSSHExecStreamAgentTimeout 超时：先按 pid 文件下回收脚本（TERM/KILL 整棵进程树），
// 再通知 Agent 取消执行流，返回 ErrExecTimeout。
func TestSSHExecStreamAgentTimeout(t *testing.T) {
	host := model.SshHost{ID: 6, Name: "RackNerd", Host: "192.0.2.10", Port: 22, Username: "root", AuthType: "password", OS: "linux"}
	agent := &fakeAgentExec{online: map[uint]bool{6: true}, caps: map[uint]string{6: "exec"}}
	var blockedID string
	agent.startFn = func(f *fakeAgentExec, hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(int, string)) error {
		if strings.Contains(command, "kill -TERM") {
			go onExit(0, "")
			return nil
		}
		blockedID = id // 原命令一直不退出，等待取消
		return nil
	}
	c := newHostExecCtx(t, agent, host)

	code, err := c.SSHExecStreamCtx(context.Background(), 6, "sleep 100", 1, nil)
	if code != -1 || !errors.Is(err, sdk.ErrExecTimeout) {
		t.Fatalf("应超时返回 ErrExecTimeout: code=%d err=%v", code, err)
	}
	starts, cancels := agent.snapshot()
	if len(starts) != 2 || !strings.Contains(starts[1].command, "kill -TERM") || !strings.Contains(starts[1].command, "ZJ_EXEC_PID=") {
		t.Fatalf("超时后应先跑按 pid 文件的回收脚本: %+v", starts)
	}
	if len(cancels) != 1 || cancels[0] != blockedID {
		t.Fatalf("回收后应取消原执行流 %q，实际 %v", blockedID, cancels)
	}
}

// TestSSHExecStreamAgentCtxCancel ctx 取消（面板「停止执行」）：与超时同样回收，
// 返回 ErrExecStopped。
func TestSSHExecStreamAgentCtxCancel(t *testing.T) {
	host := model.SshHost{ID: 6, Name: "RackNerd", Host: "192.0.2.10", Port: 22, Username: "root", AuthType: "password", OS: "linux"}
	agent := &fakeAgentExec{online: map[uint]bool{6: true}, caps: map[uint]string{6: "exec"}}
	started := make(chan struct{}, 1)
	agent.startFn = func(f *fakeAgentExec, hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(int, string)) error {
		if strings.Contains(command, "kill -TERM") {
			go onExit(0, "")
			return nil
		}
		select {
		case started <- struct{}{}:
		default:
		}
		return nil
	}
	c := newHostExecCtx(t, agent, host)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	code, err := c.SSHExecStreamCtx(ctx, 6, "sleep 100", 0, nil)
	if code != -1 || !errors.Is(err, sdk.ErrExecStopped) {
		t.Fatalf("ctx 取消应返回 ErrExecStopped: code=%d err=%v", code, err)
	}
	starts, cancels := agent.snapshot()
	if len(starts) != 2 || len(cancels) != 1 {
		t.Fatalf("取消应先回收再取消原执行流: starts=%d cancels=%d", len(starts), len(cancels))
	}
}

// TestSSHExecStreamAgentWindowsRawCommand Windows 目标不走 POSIX pid 包装，命令原样交给 Agent 默认外壳。
func TestSSHExecStreamAgentWindowsRawCommand(t *testing.T) {
	host := model.SshHost{ID: 17, Name: "Win", Host: "192.0.2.11", Port: 22, Username: "Administrator", AuthType: "key", OS: "windows"}
	agent := &fakeAgentExec{online: map[uint]bool{17: true}, caps: map[uint]string{17: "exec"}}
	agent.startFn = func(f *fakeAgentExec, hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(int, string)) error {
		go func() {
			onOutput([]byte("ok"))
			onExit(0, "")
		}()
		return nil
	}
	c := newHostExecCtx(t, agent, host)
	var got strings.Builder
	code, err := c.SSHExecStreamCtx(context.Background(), 17, "echo ok", 10, func(b []byte) { got.Write(b) })
	if code != 0 || err != nil || got.String() != "ok" {
		t.Fatalf("Windows Agent 执行应成功: code=%d err=%v out=%q", code, err, got.String())
	}
	starts, _ := agent.snapshot()
	if len(starts) != 1 || starts[0].command != "echo ok" || starts[0].shell != "" {
		t.Fatalf("Windows 命令应原样下发: %+v", starts)
	}
}
