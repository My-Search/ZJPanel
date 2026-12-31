package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/client"
)

func TestStatsLimitAndCancellation(t *testing.T) {
	var active, peak atomic.Int32
	entered := make(chan struct{}, 100)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/containers/json") {
			var list []map[string]string
			for i := range maxStatsConcurrency + 3 {
				list = append(list, map[string]string{"Id": fmt.Sprintf("%012d", i)})
			}
			json.NewEncoder(w).Encode(list)
			return
		}
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		entered <- struct{}{}
		select {
		case <-release:
			fmt.Fprint(w, `{"memory_stats":{"usage":128}}`)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	s := &Service{cli: cli, statsSlots: make(chan struct{}, maxStatsConcurrency)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() { _, err := s.ContainersStats(ctx); done <- err }()
	}
	for range maxStatsConcurrency {
		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("提前结束: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("采集未开始")
		}
	}
	cancel()
	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("取消返回 %v", err)
		}
	}
	if peak.Load() > maxStatsConcurrency || len(s.statsSlots) != 0 {
		t.Fatalf("峰值 %d, 未释放槽 %d", peak.Load(), len(s.statsSlots))
	}
	close(release)
	stats, err := s.ContainersStats(t.Context())
	if err != nil || len(stats) != maxStatsConcurrency+3 {
		t.Fatal(err, len(stats))
	}
	for i, v := range stats {
		if v.ID != fmt.Sprintf("%012d", i) || v.MemBytes != 128 {
			t.Fatalf("第 %d 条乱序或丢数据: %+v", i, v)
		}
	}
}
