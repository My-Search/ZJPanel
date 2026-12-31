package cronjobs

import "testing"

func TestDrainingRejectsNewScheduledRun(t *testing.T) {
	p := New().(*Plugin)
	p.tasks["demo"] = &Task{ID: "demo"}
	p.activeRuns.Add(1)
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
	p.activeRuns.Done()
	<-done
}
