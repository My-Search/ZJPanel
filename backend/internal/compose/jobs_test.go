package compose

import (
	"sync/atomic"
	"testing"
	"time"
)

// 空闲看门狗：有输出就不该终止；持续无输出才终止，并把任务标记为 timedOut。
func TestWatchIdle(t *testing.T) {
	old := actionIdleTimeout
	actionIdleTimeout = 80 * time.Millisecond
	t.Cleanup(func() { actionIdleTimeout = old })

	t.Run("有输出时一直不终止", func(t *testing.T) {
		job := &ActionJob{status: "running"}
		var canceled atomic.Bool
		progress := make(chan struct{}, 1)
		done := make(chan struct{})
		go watchIdle(func() { canceled.Store(true) }, job, progress, done)

		for i := 0; i < 6; i++ {
			progress <- struct{}{}
			time.Sleep(40 * time.Millisecond) // 每 40ms 一次，远小于 80ms 上限
		}
		close(done)
		if canceled.Load() {
			t.Fatal("持续有输出时不应终止任务")
		}
		if job.idleTimedOut() {
			t.Fatal("持续有输出时不应标记 timedOut")
		}
	})

	t.Run("无输出时按空闲上限终止", func(t *testing.T) {
		job := &ActionJob{status: "running"}
		var canceled atomic.Bool
		progress := make(chan struct{}, 1)
		done := make(chan struct{})
		go watchIdle(func() { canceled.Store(true) }, job, progress, done)

		deadline := time.Now().Add(2 * time.Second)
		for !canceled.Load() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		close(done)
		if !canceled.Load() {
			t.Fatal("无输出超过空闲上限应终止任务")
		}
		if !job.idleTimedOut() {
			t.Fatal("应标记 timedOut，供收尾文案区分超时与手动停止")
		}
	})

	t.Run("任务结束关闭 done 即退出，不误报超时", func(t *testing.T) {
		job := &ActionJob{status: "running"}
		var canceled atomic.Bool
		progress := make(chan struct{}, 1)
		done := make(chan struct{})
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			watchIdle(func() { canceled.Store(true) }, job, progress, done)
		}()
		close(done)
		select {
		case <-exited:
		case <-time.After(time.Second):
			t.Fatal("done 关闭后看门狗应立即退出")
		}
		if canceled.Load() || job.idleTimedOut() {
			t.Fatal("正常结束不应触发终止")
		}
	})
}

// 手动停止：只有运行中且已登记取消函数时才生效，且必须标记 stopped。
func TestActionJobRequestStop(t *testing.T) {
	job := &ActionJob{status: "running"}
	var canceled atomic.Bool

	if job.requestStop() {
		t.Fatal("尚未登记取消函数时不应报告停止成功")
	}
	job.attachCancel(func() { canceled.Store(true) })

	if !job.requestStop() {
		t.Fatal("运行中任务应可停止")
	}
	if !canceled.Load() {
		t.Fatal("requestStop 必须真正触发取消")
	}
	if !job.stopRequested() {
		t.Fatal("应标记 stopped 供收尾文案区分")
	}

	job.finish(nil)
	if job.requestStop() {
		t.Fatal("已结束的任务不应再次停止")
	}
}