package logmap

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func testSummaryService(capacity int) *Service {
	return &Service{geo: &GeoIP{}, ring: make([]Entry, capacity), ringN: capacity,
		locState: &serverLocState{Manual: &ServerLoc{Source: "manual"}}}
}

func TestSummaryCacheIsolation(t *testing.T) {
	s := testSummaryService(4)
	now := time.Now()
	for i := 0; i < 6; i++ {
		at := now
		if i == 3 {
			at = now.Add(-2 * time.Hour)
		}
		s.push(Entry{Time: at, Country: "CN", Site: "a", Status: 200, Path: fmt.Sprint(i), UA: "ua"})
	}
	// 跨环形分界，窗口中间还夹一条过期记录。
	one := s.Summary(60, 1, true)
	if one.Total != 3 || len(one.Recent) != 1 || one.Recent[0].Path != "5" {
		t.Fatal(one)
	}
	one.Recent[0].UA = ""
	one.Statuses["2xx"] = 0
	one.Sites[0].Paths[0].Count = 0
	s.locState.Manual.City = "new"
	got := s.Summary(60, 100, true)
	if got.Recent[0].UA != "ua" || got.Statuses["2xx"] != 3 || got.Sites[0].Paths[0].Count != 1 || got.ServerLocCity != "new" {
		t.Fatal(got)
	}
	if len(got.Recent) != 3 || got.Recent[1].Path != "4" || got.Recent[2].Path != "2" {
		t.Fatal(got.Recent)
	}
	if p := s.Summary(60, 100, false).Sites[0]; p.PathCount != 3 || len(p.Paths) != 0 {
		t.Fatal(p)
	}
	s.push(Entry{Time: now, Site: "a", Country: "US", Status: 404})
	if n := s.Summary(60, 1, false); n.Errors != 1 || n.Recent[0].Country != "US" {
		t.Fatal(n)
	}
	s.mask = &MaskConfig{Mode: MaskModeBlock, Block: MaskRule{Countries: []string{"US"}}}
	if n := s.Summary(60, 1, false); n.MaskedTotal != 1 || n.Recent[0].Country != "CN" {
		t.Fatal(n)
	}
	if n := s.Summary(180, 1, false); n.Total != 3 || n.MaskedTotal != 1 {
		t.Fatal(n)
	}
}

func TestSummaryCacheExpiry(t *testing.T) {
	s := testSummaryService(2)
	s.push(Entry{Time: time.Now().Add(-time.Minute + time.Second)})
	if s.Summary(1, 1, false).Total != 1 {
		t.Fatal("窗口内条目缺失")
	}
	// 使用真实的失效边界，模拟时钟前进，无需等待定时器。
	s.ring[0].Time = s.ring[0].Time.Add(-2 * time.Second)
	s.summaryCache.oldest = s.ring[0].Time
	if s.Summary(1, 1, false).Total != 0 {
		t.Fatal("没有新写入时也必须过期")
	}
}

func TestConcurrentSummaryReaders(t *testing.T) {
	s := testSummaryService(200)
	s.push(Entry{Time: time.Now(), UA: "ua"})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				r := s.Summary(60, 1, false)
				if r.Recent[0].UA != "ua" {
					t.Error("其他连接的裁剪影响了本次结果")
				}
				r.Recent[0].UA = ""
			}
		})
	}
	for range 20 {
		s.push(Entry{Time: time.Now(), UA: "ua"})
	}
	wg.Wait()
}

func FuzzPlainLogFields(f *testing.F) {
	base := mkLogLine("192.0.2.1", "/path", time.Unix(1700000000, 0).UTC())
	f.Add(base)
	f.Add(`::1 - name [22/May/2026:01:00:00 +0000] "GET / HTTP/1.1" 304 - "" "UA"`)
	f.Add(`::1 - name [time] "GET / HTTP/1.1" 304 - "" "a\"b"`)
	f.Fuzz(func(t *testing.T, line string) {
		var fields [10]string
		if !plainLogFields(line, &fields) {
			return
		}
		m := reLog.FindStringSubmatch(line)
		if m == nil || !slices.Equal(fields[1:], m[1:]) {
			t.Fatalf("快速路径与原正则不一致: %q, %v != %v", line, fields, m)
		}
	})
}

func BenchmarkPanelMapSummary(b *testing.B) {
	for _, n := range []int{100, 2000, 20000} {
		s := testSummaryService(20000)
		now := time.Now()
		for i := 0; i < n; i++ {
			s.push(Entry{IP: "192.0.2.1", Country: "XX", City: fmt.Sprint("City", i%100), Lat: 21.5, Lon: 5.5, Site: fmt.Sprintf("s%d.test", i%10), Status: 200, Bytes: 2048, Method: "GET", Path: fmt.Sprint("/path/", i%997), Time: now})
		}
		for _, cached := range []bool{false, true} {
			b.Run(fmt.Sprintf("%d/cached=%t", n, cached), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if !cached {
						s.summaryCache.sum = nil
					}
					got := s.Summary(60, 100, false)
					if got.Total != int64(n) || len(got.Recent) != 100 {
						b.Fatal(got.Total)
					}
				}
			})
		}
	}
}

func BenchmarkLogParsing(b *testing.B) {
	line := mkLogLine("192.0.2.1", "/path", time.Now())
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := parseLine(line); !ok {
			b.Fatal("普通日志解析失败")
		}
	}
}
