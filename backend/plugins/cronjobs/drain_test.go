package cronjobs

import "testing"

func TestDrainingRejectsNewScheduledRun(t *testing.T) {
	p := New().(*Plugin)
	p.tasks["demo"] = &Task{ID: "demo"}
	p.mu.Lock()
	p.active++
	p.mu.Unlock()
	done, ok := p.BeginDrain(true)
	if !ok {
		t.Fatal("未进入排空")
	}
	if _, err := p.startRun("demo"); err == nil {
		t.Fatal("停用期间再次启动了任务")
	}
	select {
	case <-done:
		t.Fatal("提前完成排空")
	default:
	}
	p.endRun()
	<-done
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
