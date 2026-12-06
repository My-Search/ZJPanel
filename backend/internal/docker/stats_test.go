package docker

import (
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
)

func TestCPUPctFromPre(t *testing.T) {
	var st container.StatsResponse
	st.CPUStats.SystemUsage = 2_000_000
	st.PreCPUStats.SystemUsage = 1_000_000
	st.CPUStats.CPUUsage.TotalUsage = 500_000
	st.PreCPUStats.CPUUsage.TotalUsage = 300_000
	// Δcpu 200000 / Δsys 1000000 × 4 核 × 100 = 80%
	pct, ok := cpuPctFromPre(&st, 4)
	if !ok || pct != 80 {
		t.Fatalf("cpuPctFromPre = %v,%v; want 80,true", pct, ok)
	}

	// 无 precpu 基线：ok=false，由采样器差分兜底
	if _, ok := cpuPctFromPre(&st, 0); ok {
		t.Fatal("cores=0 时应返回 ok=false")
	}
}

func TestRatePerSec(t *testing.T) {
	if got := ratePerSec(2048, 1024, 2); got != 512 {
		t.Fatalf("ratePerSec = %v; want 512", got)
	}
	// 计数器回绕（容器重启）：返回 0 而不是负数
	if got := ratePerSec(100, 200, 1); got != 0 {
		t.Fatalf("回绕应返回 0，实际 %v", got)
	}
	if got := ratePerSec(100, 0, 0); got != 0 {
		t.Fatalf("dt=0 应返回 0，实际 %v", got)
	}
}

func TestCalcMemUsageExcludesInactiveFile(t *testing.T) {
	var st container.StatsResponse
	st.MemoryStats.Usage = 100 << 20
	st.MemoryStats.Stats = map[string]uint64{"inactive_file": 20 << 20}
	if got := calcMemUsage(&st); got != 80<<20 {
		t.Fatalf("calcMemUsage = %d; want %d", got, 80<<20)
	}
	// cache 大于 usage 时不做减法（异常数据不能把占用算成负）
	st.MemoryStats.Stats["inactive_file"] = 200 << 20
	if got := calcMemUsage(&st); got != 100<<20 {
		t.Fatalf("calcMemUsage = %d; want %d", got, 100<<20)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[uint64]string{
		512:     "512 B",
		1536:    "1.5 KB",
		3 << 20: "3.0 MB",
		2 << 30: "2.0 GB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Fatalf("humanBytes(%d) = %q; want %q", in, got, want)
		}
	}
}

// TestSamplerDiff 首帧只建立基线，第二帧才出网络速率（模拟 WS 每 3s 请求一帧）。
func TestSamplerDiff(t *testing.T) {
	s := NewContainerSampler()
	base := time.Unix(1_700_000_000, 0)
	s.prevIn, s.prevOut, s.prevTime, s.hasPrev = 1000, 500, base, true
	s.mu.Lock()
	prevIn, prevOut := s.prevIn, s.prevOut
	s.mu.Unlock()
	if got := ratePerSec(1000+3072, prevIn, 3); got != 1024 {
		t.Fatalf("NetIn 差分 = %v; want 1024", got)
	}
	if got := ratePerSec(500+1536, prevOut, 3); got != 512 {
		t.Fatalf("NetOut 差分 = %v; want 512", got)
	}
}
