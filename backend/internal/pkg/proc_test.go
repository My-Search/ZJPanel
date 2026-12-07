package pkg

import (
	"context"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// sleepCmd 返回一个会长时间运行的命令（各平台通用）。
func sleepCmd() *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("cmd", "/c", "ping", "-n", "30", "127.0.0.1")
	}
	return exec.Command("sleep", "30")
}

// ctx 取消应立即结束进程并报告 canceled=true（面板「停止执行」依赖该行为）。
func TestWaitProcessCancel(t *testing.T) {
	cmd := sleepCmd()
	SetProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动测试命令失败: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, timedOut, canceled := WaitProcess(ctx, cmd, 0)
	if !canceled || timedOut {
		t.Fatalf("应报告 canceled=true，got canceled=%v timedOut=%v", canceled, timedOut)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("取消后进程应在宽限期内结束，耗时 %s", d)
	}
}

// timeout<=0 表示不设超时：命令正常结束后不应被判超时。
func TestWaitProcessNoTimeout(t *testing.T) {
	cmd := exec.Command("go", "env", "GOOS")
	SetProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Skipf("启动 go 失败，跳过: %v", err)
	}
	_, timedOut, canceled := WaitProcess(context.Background(), cmd, 0)
	if timedOut || canceled {
		t.Fatalf("正常结束不应标记超时/取消，got timedOut=%v canceled=%v", timedOut, canceled)
	}
}
