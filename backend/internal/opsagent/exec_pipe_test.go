package opsagent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 命令里带后台子进程时，Wait 必须只等命令本体，不能等子进程退出。
//
// 这是 host_exec「卡住」的真实成因：os/exec 在 Stdout 是 io.Writer 时会自建管道，
// 而 Wait 要等管道读到 EOF；后台子进程继承了写端且不退出 ⇒ 命令早已结束，
// Wait 却一直阻塞到子进程退出（或面板超时）。修复后由自建管道 + 独立排空协程
// 解耦，Wait 只等命令本体。
func TestLocalCommandDoesNotWaitForBackgroundChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 sleep，后台子进程语义不同")
	}
	// 后台子进程持有 stdout 写端 30 秒；命令本体立刻退出。
	proc, err := startLocalCommandProcess("sleep 30 & echo started", "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	done := make(chan struct{})
	var code int
	var waitErr error
	go func() {
		code, waitErr = proc.wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		proc.stop()
		t.Fatal("命令本体已退出，但 Wait 被后台子进程拖住（管道未解耦）")
	}
	if waitErr != nil {
		t.Fatalf("命令本体正常退出，不应有错误: %v", waitErr)
	}
	if code != 0 {
		t.Fatalf("退出码应为 0，得到 %d", code)
	}
	// 排空协程是异步的，给它一点时间把已产生的输出收进缓冲。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(proc.output().snapshot(), "started") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("未收集到命令输出: %q", proc.output().snapshot())
}

// 后台子进程持续输出时，命令本体退出后 Wait 也必须立刻返回（不能等输出停止）。
func TestLocalCommandDoesNotWaitForStreamingChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 sleep，后台子进程语义不同")
	}
	proc, err := startLocalCommandProcess("sh -c 'while true; do echo tick; sleep 0.2; done' & echo started", "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = proc.wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		proc.stop()
		t.Fatal("持续输出的后台子进程把 Wait 拖住了")
	}
}

// 后台子进程存在时，退出码仍必须是命令本体的真实退出码（不能被管道问题吞成 -1）。
func TestLocalCommandExitCodeWithBackgroundChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 sleep，后台子进程语义不同")
	}
	proc, err := startLocalCommandProcess("sleep 30 & echo hi; exit 7", "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	done := make(chan struct{})
	var code int
	go func() {
		code, _ = proc.wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		proc.stop()
		t.Fatal("Wait 被后台子进程拖住")
	}
	if code != 7 {
		t.Fatalf("应保留命令本体的退出码 7，得到 %d", code)
	}
}

// 大输出不能被管道解耦丢掉：写端关闭前产生的数据必须完整收进缓冲。
func TestLocalCommandLargeOutputIntact(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("依赖 seq 命令")
	}
	proc, err := startLocalCommandProcess("seq 1 5000", "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if code, err := proc.wait(); err != nil || code != 0 {
		t.Fatalf("执行失败: code=%d err=%v", code, err)
	}
	// 排空协程与 Wait 并发，等它把管道读空。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out := proc.output().snapshot()
		if strings.Contains(out, "5000") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("大输出未完整收集，尾部: %q", tailOf(proc.output().snapshot(), 200))
}

func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// 命令本体退出后，仍在写 stdout 的后台子进程不能被我们杀掉。
//
// 这是「停止转发」与「关闭读端」的分界线：关掉读端会让子进程下一次写时收到
// SIGPIPE 直接死掉，`python app.py &` 这类正常用法就变成「命令一退出服务就挂」。
// 本用例让子进程在父命令退出后继续写 stdout 若干次，最后落一个标记文件；
// 标记文件存在即证明它活到了最后。
func TestLocalCommandBackgroundChildSurvivesAfterExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 sleep，后台子进程语义不同")
	}
	marker := filepath.Join(t.TempDir(), "alive.txt")
	// 子进程持续写 stdout（会命中「停止转发」路径），最后写标记文件。
	script := "sh -c 'for i in $(seq 1 20); do echo tick; sleep 0.1; done; echo alive > " + marker + "' & echo started"
	proc, err := startLocalCommandProcess(script, "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if code, err := proc.wait(); err != nil || code != 0 {
		t.Fatalf("命令本体应正常退出: code=%d err=%v", code, err)
	}
	// 子进程约需 2 秒写完 20 次 tick，再落标记。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("后台子进程未活到最后：读端被关闭导致它收到 SIGPIPE")
}
