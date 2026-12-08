package relay

import "testing"

// 中继并发上限必须统计「已准入的全部流」，包括还在等目标回连的 pending。
// 否则 active 未满时 pending 可以无限增长，一条入口连接就能堆出大量待配对流。
func TestAcquireTotalCapsAllAdmittedStreams(t *testing.T) {
	s := NewService(nil, nil)
	s.maxConn = 2

	if !s.acquireTotal() || !s.acquireTotal() {
		t.Fatal("前两条流应被准入")
	}
	if s.acquireTotal() {
		t.Fatal("超过上限的流应被拒绝")
	}

	// 一条流结束，名额释放后应能再准入一条。
	s.total.Add(-1)
	if !s.acquireTotal() {
		t.Fatal("名额释放后应能再准入")
	}

	s.total.Add(-2)
	if got := s.total.Load(); got != 0 {
		t.Fatalf("total 应回零，实际 %d", got)
	}
}
