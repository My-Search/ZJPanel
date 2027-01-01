package webhooks

import (
	"context"
	"encoding/json"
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

func oneTask() Task { return Task{ID: "t1", Name: "t1", ProjectPath: "/tmp", DeployCmd: "echo"} }

func defaultHook(id string, tasks ...Task) Hook {
	if len(tasks) == 0 {
		tasks = []Task{oneTask()}
	}
	return Hook{ID: id, Tasks: tasks, SuccessMode: successAll}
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
	p.executeTaskFn = func(ctx context.Context, h Hook, task Task, run *liveRun, tr *liveTask) {
		key := run.RunID + ":" + task.ID
		rec.started <- key
		select {
		case <-rec.release:
			p.appendTaskOut(tr, []byte("ok\n"))
			p.finishTask(run, tr, statusSuccess, 0)
		case <-ctx.Done():
			p.appendTaskOut(tr, []byte("interrupted\n"))
			p.finishTask(run, tr, statusStopped, -1)
		}
		rec.finished <- key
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
		t.Fatalf("%s 不应启动，却启动了 %s", what, id)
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

func taskStatuses(t *testing.T, p *Plugin, runID string) map[string]string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]string{}
	run := p.runs[runID]
	if run == nil {
		t.Fatalf("run=%s 不存在", runID)
	}
	for _, tr := range run.tasks {
		out[tr.Task.ID] = tr.status
	}
	return out
}

// 默认（onBusy 为空）等价于「打断」：后来者取消正在执行的，等它退出后新的才启动。
func TestBusyReplaceIsDefault(t *testing.T) {
	p, rec := newPolicyPlugin(t, defaultHook("h"))

	first, err := p.startRun("h")
	if err != nil {
		t.Fatalf("首次触发失败: %v", err)
	}
	if got := awaitRun(t, rec.started, "首个执行"); got != first.RunID+":t1" {
		t.Fatalf("首个执行不符: %s", got)
	}

	second, err := p.startRun("h")
	if err != nil {
		t.Fatalf("后来触发失败: %v", err)
	}
	if second.RunID == first.RunID {
		t.Fatal("后来触发应创建新的 run")
	}
	waitStatus(t, p, first.RunID, statusStopped)
	// 被中断的执行必须留下说明
	p.mu.Lock()
	firstOut := string(p.runs[first.RunID].tasks[0].buf)
	p.mu.Unlock()
	if firstOut == "" {
		t.Fatal("被打断的执行应写入面板侧说明")
	}

	// 旧的退出后才启动新的（严格串行）
	if got := awaitRun(t, rec.started, "第二次执行"); got != second.RunID+":t1" {
		t.Fatalf("第二个启动的执行应为新 run，got %s", got)
	}
	rec.release <- struct{}{}
	waitStatus(t, p, second.RunID, statusSuccess)
}

// 「跳过」：已有执行时不创建新的 run，只留一条「已跳过」历史记录。
func TestBusySkipRecordsSkippedLog(t *testing.T) {
	h := defaultHook("h")
	h.OnBusy = busySkip
	p, rec := newPolicyPlugin(t, h)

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
	if len(logs) != 1 || logs[0].Status != statusSkipped || logs[0].RunID == "" || logs[0].Message == "" {
		t.Fatalf("应留一条「已跳过」历史记录，got %+v", logs)
	}
	waitStatus(t, p, first.RunID, statusRunning)
}

// 「排队」：按触发顺序一个接一个执行。
func TestBusyQueueRunsSequentially(t *testing.T) {
	h := defaultHook("h")
	h.OnBusy = busyQueue
	p, rec := newPolicyPlugin(t, h)

	runs := make([]*liveRun, 0, 3)
	for i := 0; i < 3; i++ {
		run, err := p.startRun("h")
		if err != nil {
			t.Fatalf("第 %d 次触发失败: %v", i+1, err)
		}
		runs = append(runs, run)
	}
	// 后两个都在排队，只有第一个在跑
	if got := awaitRun(t, rec.started, "首个执行"); got != runs[0].RunID+":t1" {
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
			if got := awaitRun(t, rec.started, "出队执行"); got != run.RunID+":t1" {
				t.Fatalf("第 %d 个出队顺序不符: %s != %s", i+1, got, run.RunID+":t1")
			}
		}
		rec.release <- struct{}{}
		waitStatus(t, p, run.RunID, statusSuccess)
	}
}

// 排队上限：满 20 后再触发按跳过处理并留记录。
func TestBusyQueueFullFallsBackToSkip(t *testing.T) {
	h := defaultHook("h")
	h.OnBusy = busyQueue
	p, rec := newPolicyPlugin(t, h)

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
	h := defaultHook("h")
	h.OnBusy = busyQueue
	p, rec := newPolicyPlugin(t, h)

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
	waitStatus(t, p, first.RunID, statusSuccess)
	expectNoStart(t, rec.started, "已取消排队的执行")
}

// 多个任务并行启动；全部成功后整组成功。
func TestParallelTasksRunAndSucceedTogether(t *testing.T) {
	tasks := []Task{
		{ID: "t1", Name: "构建", ProjectPath: "/tmp", DeployCmd: "echo 1"},
		{ID: "t2", Name: "测试", ProjectPath: "/tmp", DeployCmd: "echo 2"},
	}
	p, rec := newPolicyPlugin(t, defaultHook("h", tasks...))
	run, err := p.startRun("h")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		got := awaitRun(t, rec.started, "并行任务启动")
		seen[got] = true
	}
	if !seen[run.RunID+":t1"] || !seen[run.RunID+":t2"] {
		t.Fatalf("两个任务都应并行启动，got %v", seen)
	}
	rec.release <- struct{}{}
	rec.release <- struct{}{}
	waitStatus(t, p, run.RunID, statusSuccess)
	for id, st := range taskStatuses(t, p, run.RunID) {
		if st != statusSuccess {
			t.Fatalf("任务 %s 应成功，got %s", id, st)
		}
	}
}

// 全部成功模式：任一任务失败立即取消其余任务，整组定稿为 failed。
func TestFailFastCancelsSiblingTasks(t *testing.T) {
	tasks := []Task{
		{ID: "t1", Name: "失败任务", ProjectPath: "/tmp", DeployCmd: "fail"},
		{ID: "t2", Name: "长任务 A", ProjectPath: "/tmp", DeployCmd: "sleep"},
		{ID: "t3", Name: "长任务 B", ProjectPath: "/tmp", DeployCmd: "sleep"},
	}
	p := New().(*Plugin)
	h := defaultHook("h", tasks...)
	p.hooks["h"] = &h
	started := make(chan string, 3)
	failNow := make(chan struct{})
	p.executeTaskFn = func(ctx context.Context, _ Hook, task Task, run *liveRun, tr *liveTask) {
		started <- task.ID
		if task.ID == "t1" {
			<-failNow
			p.appendTaskOut(tr, []byte("boom\n"))
			p.finishTask(run, tr, statusFailed, 2)
			return
		}
		<-ctx.Done()
		p.appendTaskOut(tr, []byte("canceled\n"))
		p.finishTask(run, tr, statusStopped, -1)
	}
	run, err := p.startRun("h")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		awaitRun(t, started, "任务启动")
	}
	close(failNow)
	waitStatus(t, p, run.RunID, statusFailed)

	sts := taskStatuses(t, p, run.RunID)
	if sts["t1"] != statusFailed || sts["t2"] != statusCanceled || sts["t3"] != statusCanceled {
		t.Fatalf("失败任务应为 failed，其余任务应被连带取消，got %v", sts)
	}
	p.mu.Lock()
	rl := p.runs[run.RunID].snapshot()
	p.mu.Unlock()
	if rl.FailedTaskID != "t1" || rl.ExitCode != 2 {
		t.Fatalf("整组应记录首个失败任务与退出码，got %+v", rl)
	}
}

// 各自独立模式：一个任务失败不会取消其它任务，最终各自状态保留但整组为 failed。
func TestIndependentModeDoesNotCancelSiblings(t *testing.T) {
	tasks := []Task{
		{ID: "t1", ProjectPath: "/tmp", DeployCmd: "fail"},
		{ID: "t2", ProjectPath: "/tmp", DeployCmd: "ok"},
	}
	p := New().(*Plugin)
	h := defaultHook("h", tasks...)
	h.SuccessMode = successIndependent
	p.hooks["h"] = &h
	started := make(chan string, 2)
	failNow := make(chan struct{})
	allowSecond := make(chan struct{})
	secondCanceled := make(chan bool, 1)
	p.executeTaskFn = func(ctx context.Context, _ Hook, task Task, run *liveRun, tr *liveTask) {
		started <- task.ID
		if task.ID == "t1" {
			<-failNow
			p.finishTask(run, tr, statusFailed, 5)
			return
		}
		select {
		case <-allowSecond:
			secondCanceled <- false
			p.finishTask(run, tr, statusSuccess, 0)
		case <-ctx.Done():
			secondCanceled <- true
			p.finishTask(run, tr, statusStopped, -1)
		}
	}
	run, err := p.startRun("h")
	if err != nil {
		t.Fatal(err)
	}
	awaitRun(t, started, "任务 1 启动")
	awaitRun(t, started, "任务 2 启动")
	close(failNow)
	// 等 t1 收尾后确认 t2 仍在运行（未被取消）
	time.Sleep(80 * time.Millisecond)
	if got := p.state(run); got != statusRunning {
		t.Fatalf("独立模式下 t1 失败不应结束整组，got %s", got)
	}
	close(allowSecond)
	if canceled := <-secondCanceled; canceled {
		t.Fatal("独立模式下其它任务不应被取消")
	}
	waitStatus(t, p, run.RunID, statusFailed)
	sts := taskStatuses(t, p, run.RunID)
	if sts["t1"] != statusFailed || sts["t2"] != statusSuccess {
		t.Fatalf("各任务应保留各自结果，got %v", sts)
	}
	p.mu.Lock()
	rl := p.runs[run.RunID].snapshot()
	p.mu.Unlock()
	if rl.ExitCode != 5 {
		t.Fatalf("整组退出码应为失败任务退出码 5，got %d", rl.ExitCode)
	}
}

// 停止整组：所有运行中任务一起中断，整组为 stopped。
func TestStopRunCancelsAllParallelTasks(t *testing.T) {
	tasks := []Task{
		{ID: "t1", ProjectPath: "/tmp", DeployCmd: "sleep"},
		{ID: "t2", ProjectPath: "/tmp", DeployCmd: "sleep"},
	}
	p := New().(*Plugin)
	h := defaultHook("h", tasks...)
	p.hooks["h"] = &h
	started := make(chan string, 2)
	p.executeTaskFn = func(ctx context.Context, _ Hook, task Task, run *liveRun, tr *liveTask) {
		started <- task.ID
		<-ctx.Done()
		p.finishTask(run, tr, statusStopped, -1)
	}
	run, err := p.startRun("h")
	if err != nil {
		t.Fatal(err)
	}
	awaitRun(t, started, "任务 1 启动")
	awaitRun(t, started, "任务 2 启动")
	if !p.stopRun(run.RunID) {
		t.Fatal("运行中的执行组应可停止")
	}
	waitStatus(t, p, run.RunID, statusStopped)
	sts := taskStatuses(t, p, run.RunID)
	if sts["t1"] != statusStopped || sts["t2"] != statusStopped {
		t.Fatalf("手动停止应同步停止所有任务，got %v", sts)
	}
}

// 旧 hooks.json 的单任务字段只在读取时迁移为 tasks[0]；新结构直接读取不产生迁移。
func TestMigrateLegacyHook(t *testing.T) {
	legacy := []byte(`{"id":"h","secret":"s","projectPath":"/opt/a","deployCmd":"bash update.sh","sshHostId":7,"notifyMail":"a@b.c","onBusy":"queue","enabled":true}`)
	h, migrated := migrateHook("h", legacy)
	if !migrated || len(h.Tasks) != 1 {
		t.Fatalf("旧单任务配置应迁移为一个任务，got migrated=%v tasks=%+v", migrated, h.Tasks)
	}
	if h.Tasks[0].ProjectPath != "/opt/a" || h.Tasks[0].DeployCmd != "bash update.sh" || h.Tasks[0].SSHHostID != 7 || h.Tasks[0].ID == "" {
		t.Fatalf("迁移后的任务字段不符: %+v", h.Tasks[0])
	}
	if h.SuccessMode != successAll || h.OnBusy != busyQueue || h.Secret != "s" {
		t.Fatalf("迁移后应保留配置并补默认成功条件: %+v", h)
	}

	modern := []byte(`{"id":"h","tasks":[{"id":"a1","projectPath":"/opt/a","deployCmd":"make"}],"successMode":"independent","enabled":true}`)
	h2, migrated2 := migrateHook("h", modern)
	if migrated2 || len(h2.Tasks) != 1 || h2.Tasks[0].ID != "a1" || h2.SuccessMode != successIndependent {
		t.Fatalf("新结构不应再次迁移: migrated=%v hook=%+v", migrated2, h2)
	}
	if b, _ := json.Marshal(h2); !json.Valid(b) {
		t.Fatalf("序列化结果非法: %s", b)
	}
}
