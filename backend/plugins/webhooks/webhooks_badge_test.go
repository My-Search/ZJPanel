package webhooks

import (
	"sync"
	"testing"
	"time"

	sdk "zjpanel/backend/sdk/plugin"
)

// badgeCtx 只实现菜单角标、日志与通知，其余 sdk.Context 能力（嵌入的 nil 接口）不会被这些测试调用。
type badgeCtx struct {
	sdk.Context
	mu     sync.Mutex
	badges []int
}

func (b *badgeCtx) SetMenuBadge(n int) {
	b.mu.Lock()
	b.badges = append(b.badges, n)
	b.mu.Unlock()
}
func (b *badgeCtx) Logf(string, ...any) {}

func (b *badgeCtx) Notify(string, string, string, string) {}

func (b *badgeCtx) last() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.badges) == 0 {
		return -1
	}
	return b.badges[len(b.badges)-1]
}

// 侧栏角标 = 进行中的执行数；全部结束后必须清零。
func TestMenuBadgeTracksRunningRuns(t *testing.T) {
	p := New().(*Plugin)
	bc := &badgeCtx{}
	p.ctx = bc
	p.runs["a"] = &liveRun{RunID: "a", status: "running"}
	p.runs["b"] = &liveRun{RunID: "b", status: "success"}
	p.syncMenuBadge()
	if got := bc.last(); got != 1 {
		t.Fatalf("进行中 1 个时角标应为 1，got %d", got)
	}
	p.runs["a"].status = "success"
	p.syncMenuBadge()
	if got := bc.last(); got != 0 {
		t.Fatalf("全部结束后角标应清零，got %d", got)
	}
}

// finalizeRun 收尾时也要刷新角标（执行结束 → 数字减少）。
func TestFinishRunClearsBadge(t *testing.T) {
	p := New().(*Plugin)
	bc := &badgeCtx{}
	p.ctx = bc
	run := &liveRun{
		RunID: "r", HookID: "h", started: time.Now(), status: statusRunning, successMode: successAll,
		subs: map[chan struct{}]struct{}{}, done: make(chan struct{}),
		tasks: []*liveTask{{Task: Task{ID: "t1"}, status: statusSuccess, exitCode: 0, closed: true}},
	}
	p.runs[run.RunID] = run
	p.runOrder = []string{run.RunID}
	p.syncMenuBadge()
	if got := bc.last(); got != 1 {
		t.Fatalf("执行中角标应为 1，got %d", got)
	}
	p.finalizeRun(run)
	if got := bc.last(); got != 0 {
		t.Fatalf("结束后角标应清零，got %d", got)
	}
}

// 没有运行时上下文（单元测试/插件未初始化）时不得 panic。
func TestMenuBadgeWithoutContext(t *testing.T) {
	p := New().(*Plugin)
	p.runs["a"] = &liveRun{RunID: "a", status: "running"}
	p.syncMenuBadge()
}
