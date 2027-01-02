package webhooks

import (
	"testing"
	"time"
)

func TestDrainFinishesRunningAndSkipsQueue(t *testing.T) {
	h := defaultHook("h")
	h.OnBusy = busyQueue
	p, r := newPolicyPlugin(t, h)
	first, err := p.startRun("h")
	if err != nil {
		t.Fatal(err)
	}
	awaitRun(t, r.started, "首个任务")
	second, err := p.startRun("h")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.BeginDrain(false); ok {
		t.Fatal("配置重载不应抢占已有任务")
	}
	done, ok := p.BeginDrain(true)
	if !ok {
		t.Fatal("未进入排空")
	}
	waitStatus(t, p, second.RunID, statusSkipped)
	if _, err = p.startRun("h"); err == nil {
		t.Fatal("排空中接受了新任务")
	}
	select {
	case <-done:
		t.Fatal("仍有任务时提前退出")
	default:
	}
	r.release <- struct{}{}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("排空未结束")
	}
	waitStatus(t, p, first.RunID, "success")
	expectNoStart(t, r.started, "排队任务")
}

// 无在途任务时 BeginDrain 必须同步收口，否则紧接着重新启用会因后台 goroutine 尚未关通道而误判排空中。
func TestBeginDrainClosesImmediatelyWithoutActiveRuns(t *testing.T) {
	p := New().(*Plugin)
	done, ok := p.BeginDrain(true)
	if !ok {
		t.Fatal("未进入排空")
	}
	select {
	case <-done:
	default:
		t.Fatal("无在途任务时排空通道应立即关闭")
	}
}
