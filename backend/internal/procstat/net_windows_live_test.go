//go:build windows && etwlive && (amd64 || arm64)

package procstat

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// TestETWLiveCapture 真机验证 ETW 链路：建实时会话 → 本进程跑一大段回环流量 →
// Sample 里能看到该 PID 的收发字节增长。创建实时会话需要管理员，默认不跑：
//
//	go test -tags etwlive -run TestETWLiveCapture -v ./internal/procstat
//
// （Windows 上请在管理员 PowerShell 里执行。）
func TestETWLiveCapture(t *testing.T) {
	s := newNetSampler().(*windowsNetSampler)
	defer s.Close()

	pid := int32(os.Getpid())
	pids := []int32{pid}

	// 首次 Sample 建会话；此时还没有基线，值应为 0 且 supported=true。
	first, ok := s.Sample(pids)
	if !ok {
		t.Fatalf("ETW 会话没有建起来（callbacks=%d）：请用管理员身份运行", s.callbacks.Load())
	}
	base := first[pid].in + first[pid].out

	payload := bytes.Repeat([]byte("z"), 4<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // 收 4MB
		_, _ = w.Write(payload)            // 回 4MB（本进程同时是客户端和服务端）
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 20 * time.Second}
	for i := 0; i < 5; i++ {
		resp, err := client.Post(srv.URL, "application/octet-stream", bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("第 %d 轮回环请求失败: %v", i+1, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// FlushTimer=1s：给事件投递留出时间，轮询到看到字节为止。
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got, ok := s.Sample(pids)
		if !ok {
			t.Fatalf("ETW 会话中途退出（callbacks=%d）", s.callbacks.Load())
		}
		if got[pid].in+got[pid].out > base+1<<20 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("回环流量约 40MB，ETW 20 秒内仍未累计到字节（callbacks=%d）", s.callbacks.Load())
}
