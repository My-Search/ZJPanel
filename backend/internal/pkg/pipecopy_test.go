package pkg

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// safeBuf 并发安全的缓冲（排空协程写、测试读）。
type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// 写端关闭后必须读到 EOF 并结束，数据完整转发。
func TestDrainPipeForwardsUntilEOF(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("建管道失败: %v", err)
	}
	var out safeBuf
	_, done := DrainPipe(pr, &out)

	if _, err := pw.WriteString("hello-drain"); err != nil {
		t.Fatalf("写管道失败: %v", err)
	}
	_ = pw.Close()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("写端关闭后排空协程应结束")
	}
	if got := out.String(); got != "hello-drain" {
		t.Fatalf("转发内容不符: %q", got)
	}
}

// 写端仍被持有（模拟后台子进程）时 done 不关闭，但 stopForward 后不再转发，
// 且读取继续 —— 否则子进程会因管道写满而阻塞。
func TestDrainPipeStopForwardKeepsReading(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("建管道失败: %v", err)
	}
	var out safeBuf
	stop, done := DrainPipe(pr, &out)

	if _, err := pw.WriteString("before"); err != nil {
		t.Fatalf("写管道失败: %v", err)
	}
	// 等第一段被转发，避免与 stop 竞争。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "before") {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "before") {
		t.Fatalf("停止转发前的数据应被转发，得到 %q", out.String())
	}

	stop()
	select {
	case <-done:
		t.Fatal("写端未关闭时排空协程不应结束")
	case <-time.After(100 * time.Millisecond):
	}

	// 停止转发后继续写：数据被丢弃，但写入不能阻塞（读取仍在进行）。
	writeDone := make(chan struct{})
	go func() {
		// 远超管道缓冲（64KB），若读取停止这里会永久阻塞。
		chunk := bytes.Repeat([]byte("x"), 4096)
		for i := 0; i < 64; i++ {
			if _, err := pw.Write(chunk); err != nil {
				break
			}
		}
		close(writeDone)
	}()
	select {
	case <-writeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("停止转发后写入阻塞：读取必须继续，否则后台子进程会被卡死")
	}
	if strings.Contains(out.String(), "xxxx") {
		t.Fatal("停止转发后不应再有数据写入目标 writer")
	}

	_ = pw.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("写端关闭后应结束")
	}
}
