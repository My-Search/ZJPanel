package webhooks

import (
	"context"
	"errors"
	"testing"
	"time"
)

// recorder 记录测试用执行器的启动/结束顺序。
type recorder struct {
	started  chan string
	finished chan string
	release  chan struct{} // 每次发送一个令牌放行一次执行
}

// newPolicyPlugin 构造一个带假执行器的插件：假执行器在 started 上登记、阻塞到 release 或 ctx 取消。
func newPolicyPlugin(t *testing.T, hook Hook) (*Plugin, *recorder) {
	t.Helper()
	p := New().(*Plugin)
	hook.CreatedAt = "2026-01-01T00:00:00Z"
	p.hooks[hook.ID] = &hook
	rec := &recorder{
		started:  make(chan string, 32),
		finished: make(chan string, 32),
		release:  make(chan struct{}, 32),
	}
	p.executeFn = func(ctx context.Context, cancel context.CancelFunc, h Hook, run *liveRun) {
		defer cancel()
		rec.started <- run.RunID
		select {
		case <-rec.release:
			p.appendOut(run, []byte("ok\n"))
			p.finishRun(run, "success", 0)
		case <-ctx.Done():
			p.appendOut(run, []byte("interrupted\n"))
			p.finishRun(run, "stopped", -1)
		}
		p.pumpHook(run.HookID) // 与真实 execute 一致：收尾后接上排队中的下一次
		rec.finished <- run.RunID
	}
	return p, rec
}

func awaitRun(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(2 * time.Second):
		t.Fatalf("%s 超时", what)
		return ""
	}
}

func expectNoStart(t *testing.T, ch <-chan string, what string) {
	t.Helper()
	select {
	case id := <-ch:
		t.Fatalf("%s 不应启动，却启动了 run=%s", what, id)
	case <-time.After(80 * time.Millisecond):
	}
}

func waitStatus(t *testing.T, p *Plugin, runID, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.state(p.runs[runID]) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run=%s 状态应为 %s，实际 %s", runID, want, p.state(p.runs[runID]))
}

// 默认（onBusy 为空）等价于「打断」：后来者取消正在执行的，等它退出后新的才启动。
func TestBusyReplaceIsDefault(t *testing.T) {
	p, rec := newPolicyPlugin(t, Hook{ID: "h", ProjectPath: "/tmp", DeployCmd: "echo"})

	first, err := p.startRun("h")
	if err != nil {
		t.Fatalf("首次触发失败: %v", err)
	}
	if got := awaitRun(t, rec.started, "首个执行"); got != first.RunID {
		t.Fatalf("首个执行 runId 不符: %s != %s", got, first.RunID)
	}

	second, err := p.startRun("h")
	if err != nil {
		t.Fatalf("后来触发失败: %v", err)
	}
	if second.RunID == first.RunID {
		t.Fatal("后来触发应创建新的 run")
	}
	waitStatus(t, p, first.RunID, statusStopped)
	// 被中断的 run 必须留下说明
	p.mu.Lock()
	firstOut := string(p.runs[first.RunID].buf)
	p.mu.Unlock()
	if firstOut == "" {
		t.Fatal("被打断的执行应写入面板侧说明")
	}

	// 旧的退出后才启动新的（严格串行）
	if got := awaitRun(t, rec.started, "第二次执行"); got != second.RunID {
		t.Fatalf("第二个启动的执行应为新 run，got %s", got)
	}
	rec.release <- struct{}{}
	waitStatus(t, p, second.RunID, "success")
}

// 「跳过」：已有执行时不创建新的 run，只留一条「已跳过」历史记录。
func TestBusySkipRecordsSkippedLog(t *testing.T) {
	p, rec := newPolicyPlugin(t, Hook{ID: "h", ProjectPath: "/tmp", DeployCmd: "echo", OnBusy: busySkip})

	first, err := p.startRun("h")
	if err != nil {
		t.Fatalf("首次触发失败: %v", err)
	}
	awaitRun(t, rec.started, "首个执行")

	second, err := p.startRun("h")
	if !errors.Is(err, errHookBusy) {
		t.Fatalf("应返回 errHookBusy，got run=%v err=%v", second, err)
	}
	if second != nil {
		t.Fatalf("跳过时不应创建 run，got %v", second)
	}
	expectNoStart(t, rec.started, "被跳过的触发")

	p.mu.Lock()
	logs := append([]RunLog(nil), p.logs["h"]...)
	p.mu.Unlock()
	if len(logs) != 1 || logs[0].Status != statusSkipped || logs[0].RunID == "" || logs[0].Output == "" {
		t.Fatalf("应留一条「已跳过」历史记录，got %+v", logs)
	}
	waitStatus(t, p, first.RunID, statusRunning)
}

// 「排队」：按触发顺序一个接一个执行。
func TestBusyQueueRunsSequentially(t *testing.T) {
	p, rec := newPolicyPlugin(t, Hook{ID: "h", ProjectPath: "/tmp", DeployCmd: "echo", OnBusy: busyQueue})

	runs := make([]*liveRun, 0, 3)
	for i := 0; i < 3; i++ {
		run, err := p.startRun("h")
		if err != nil {
			t.Fatalf("第 %d 次触发失败: %v", i+1, err)
		}
		runs = append(runs, run)
	}
	// 后两个都在排队，只有第一个在跑
	if got := awaitRun(t, rec.started, "首个执行"); got != runs[0].RunID {
		t.Fatalf("首个执行不符: %s", got)
	}
	expectNoStart(t, rec.started, "排队中的执行")
	for _, run := range runs[1:] {
		if got := p.state(run); got != statusQueued {
			t.Fatalf("第二个/第三个应处于排队中，got %s", got)
		}
	}

	for i, run := range runs {
		if i > 0 {
			if got := awaitRun(t, rec.started, "出队执行"); got != run.RunID {
				t.Fatalf("第 %d 个出队顺序不符: %s != %s", i+1, got, run.RunID)
			}
		}
		rec.release <- struct{}{}
		waitStatus(t, p, run.RunID, "success")
	}
}

// 排队上限：满 20 后再触发按跳过处理并留记录。
func TestBusyQueueFullFallsBackToSkip(t *testing.T) {
	p, rec := newPolicyPlugin(t, Hook{ID: "h", ProjectPath: "/tmp", DeployCmd: "echo", OnBusy: busyQueue})

	first, err := p.startRun("h")
	if err != nil {
		t.Fatalf("首次触发失败: %v", err)
	}
	awaitRun(t, rec.started, "首个执行")
	for i := 0; i < maxQueuePerHook; i++ {
		if _, err := p.startRun("h"); err != nil {
			t.Fatalf("第 %d 次排队失败: %v", i+1, err)
		}
	}
	if _, err := p.startRun("h"); !errors.Is(err, errHookBusy) {
		t.Fatalf("队列满时应按跳过处理，got %v", err)
	}
	p.mu.Lock()
	logs := append([]RunLog(nil), p.logs["h"]...)
	p.mu.Unlock()
	if len(logs) != 1 || logs[0].Status != statusSkipped {
		t.Fatalf("队列满应留「已跳过」记录，got %+v", logs)
	}
	waitStatus(t, p, first.RunID, statusRunning)
}

// 排队中的执行可以直接取消排队：移出队列并定稿为 stopped，不会被执行。
func TestStopQueuedRun(t *testing.T) {
	p, rec := newPolicyPlugin(t, Hook{ID: "h", ProjectPath: "/tmp", DeployCmd: "echo", OnBusy: busyQueue})

	first, err := p.startRun("h")
	if err != nil {
		t.Fatalf("首次触发失败: %v", err)
	}
	awaitRun(t, rec.started, "首个执行")
	second, err := p.startRun("h")
	if err != nil {
		t.Fatalf("排队触发失败: %v", err)
	}
	if !p.stopRun(second.RunID) {
		t.Fatal("排队中的执行应可取消")
	}
	waitStatus(t, p, second.RunID, statusStopped)

	rec.release <- struct{}{}
	waitStatus(t, p, first.RunID, "success")
	expectNoStart(t, rec.started, "已取消排队的执行")
}
