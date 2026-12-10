package cronjobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSplitUTF8(t *testing.T) {
	whole, rest := splitUTF8([]byte("你\xe5"))
	if string(whole) != "你" || len(rest) != 1 {
		t.Fatalf("截断多字节字符时应保留完整部分，got whole=%q rest=%v", whole, rest)
	}
	next := append(append([]byte{}, rest...), []byte("\xa5\xbd")...)
	if whole2, rest2 := splitUTF8(next); string(whole2) != "好" || len(rest2) != 0 {
		t.Fatalf("补齐后应输出完整字符，got whole=%q rest=%v", whole2, rest2)
	}
	if whole, rest := splitUTF8([]byte("ok\n")); string(whole) != "ok\n" || len(rest) != 0 {
		t.Fatalf("ASCII 应原样返回，got whole=%q rest=%v", whole, rest)
	}
}

func TestLogsIncludesRunning(t *testing.T) {
	p := New().(*Plugin)
	run := &liveRun{
		RunID: "r1", TaskID: "t", StartAt: "2026-01-01 00:00:00", started: time.Now(),
		status: "running", subs: map[chan struct{}]struct{}{}, done: make(chan struct{}),
	}
	p.runs[run.RunID] = run
	p.runOrder = []string{run.RunID}
	p.logs["t"] = []RunLog{{RunID: "r0", TaskID: "t", Status: "success", Output: "done"}}

	req := httptest.NewRequest(http.MethodGet, "/logs/t", nil)
	req.Header.Set("X-Plugin-Path", "/logs/t")
	rec := httptest.NewRecorder()
	p.apiLogs(rec, req)

	var got []RunLog
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析日志响应失败: %v", err)
	}
	if len(got) != 2 || got[0].Status != "running" || got[1].Status != "success" {
		t.Fatalf("进行中的执行应排在历史之前，got %+v", got)
	}
}

func TestRunStreamChunksLargeOutput(t *testing.T) {
	p := New().(*Plugin)
	run := &liveRun{
		RunID: "r3", TaskID: "t", StartAt: "2026-01-01 00:00:00", started: time.Now(),
		status: "success", closed: true, subs: map[chan struct{}]struct{}{}, done: make(chan struct{}),
		buf: []byte(strings.Repeat("0123456789", 10000)), // 100KB，必须分多条 SSE 事件
	}
	p.runs[run.RunID] = run

	req := httptest.NewRequest(http.MethodGet, "/runs/r3/stream", nil)
	req.Header.Set("X-Plugin-Path", "/runs/r3/stream")
	rec := httptest.NewRecorder()
	p.apiRunStream(rec, req)

	body := rec.Body.String()
	if got := strings.Count(body, `"type":"out"`); got < 2 {
		t.Fatalf("大输出应拆成多条事件，got %d：%s", got, body[:200])
	}
	if !strings.Contains(body, `"type":"done"`) {
		t.Fatalf("大输出结束后应发送 done 事件：%s", body[len(body)-200:])
	}
}

func TestRunStreamSSE(t *testing.T) {
	p := New().(*Plugin)
	run := &liveRun{
		RunID: "r2", TaskID: "t", StartAt: "2026-01-01 00:00:00", started: time.Now(),
		status: "running", subs: map[chan struct{}]struct{}{}, done: make(chan struct{}),
	}
	p.runs[run.RunID] = run
	p.appendOut(run, []byte("hello "))

	req := httptest.NewRequest(http.MethodGet, "/runs/r2/stream", nil)
	req.Header.Set("X-Plugin-Path", "/runs/r2/stream")
	rec := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		p.apiRunStream(rec, req)
		close(finished)
	}()

	time.Sleep(50 * time.Millisecond)
	p.appendOut(run, []byte("世界"))
	p.finishRun(run, "success", 0, false)

	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("执行结束后 SSE 应立即收尾并返回")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type 应为 text/event-stream，got %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{`"type":"out"`, "hello", "世界", `"type":"done"`, `"exitCode":0`} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE 响应缺少 %q：%s", want, body)
		}
	}
}

// 停止接口：进行中的执行返回 ok=true 并触发取消；已结束的执行返回 ok=false（幂等）。
func TestApiRunStop(t *testing.T) {
	p := New().(*Plugin)
	ctx, cancel := context.WithCancel(context.Background())
	run := &liveRun{
		RunID: "r9", TaskID: "t", StartAt: "2026-01-01 00:00:00", started: time.Now(),
		status: "running", cancel: cancel, subs: map[chan struct{}]struct{}{}, done: make(chan struct{}),
	}
	p.runs[run.RunID] = run

	req := httptest.NewRequest(http.MethodPost, "/runs/r9/stop", nil)
	req.Header.Set("X-Plugin-Path", "/runs/r9/stop")
	rec := httptest.NewRecorder()
	p.apiRunStop(rec, req)
	if !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("进行中的执行应停止成功，got %s", rec.Body.String())
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("停止后 ctx 应被取消")
	}

	// 再次点击：执行已结束语义（此处直接标记 closed 模拟）
	p.finishRun(run, "stopped", -1, false)
	req2 := httptest.NewRequest(http.MethodPost, "/runs/r9/stop", nil)
	req2.Header.Set("X-Plugin-Path", "/runs/r9/stop")
	rec = httptest.NewRecorder()
	p.apiRunStop(rec, req2)
	if !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Fatalf("已结束的执行重复停止应返回 ok=false，got %s", rec.Body.String())
	}
}

// 本机命令：Timeout=0 不设超时，可由 ctx 取消结束，状态记为 stopped。
func TestExecuteStopLocalCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("本机执行依赖 bash")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("环境缺少 bash")
	}
	p := New().(*Plugin)
	ctx, cancel := context.WithCancel(context.Background())
	run := &liveRun{
		RunID: "r10", TaskID: "t", StartAt: "2026-01-01 00:00:00", started: time.Now(),
		status: "running", cancel: cancel, subs: map[chan struct{}]struct{}{}, done: make(chan struct{}),
	}
	p.runs[run.RunID] = run
	go p.execute(ctx, cancel, Task{ID: "t", Name: "t", Command: "sleep 30", Timeout: 0}, run)

	time.Sleep(300 * time.Millisecond)
	if !p.stopRun("r10") {
		t.Fatal("进行中的执行应可停止")
	}
	select {
	case <-run.done:
	case <-time.After(10 * time.Second):
		t.Fatal("停止后执行应在宽限期内结束")
	}
	rl := run.snapshot()
	if rl.Status != "stopped" {
		t.Fatalf("停止后状态应为 stopped，got %q", rl.Status)
	}
}
