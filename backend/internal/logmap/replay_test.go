package logmap

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/pkg"
)

func replayService(dir string, size int) *Service {
	s := testSummaryService(size)
	s.cfg = &pkg.Config{DataDir: dir, NginxLogsDir: dir}
	s.offsets = map[string]int64{}
	s.lastStat = map[string]fileStat{}
	s.subs = map[chan Entry]bool{}
	s.startedAt = time.Now()
	return s
}

func TestReplayRestoresWindowAndHealth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	old := time.Now().Add(-10 * time.Minute)
	line := func(n int) string { return mkLogLine("192.0.2.1", fmt.Sprintf("/item/%d", n), old) }
	content := strings.Join([]string{line(1), "bad", line(2), "", line(3), line(4), line(5), line(6), line(7)}, "\n")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(content)
	first := replayService(dir, 3)
	first.tailLogs()
	stored, err := os.ReadFile(first.replay[path].path)
	if err != nil || strings.Contains(string(stored), "192.0.2.1") || strings.Contains(string(stored), "/item/") {
		t.Fatalf("检查点缺失或包含请求明细: %v", err)
	}
	second := replayService(dir, 3)
	ch, cancel := second.Subscribe()
	defer cancel()
	second.tailLogs()
	if second.replay[path].verified == 0 || second.count != 6 || len(ch) != 0 {
		t.Fatal("未复用检查点、计数错误或错误重放了历史请求")
	}
	got := second.Summary(60, 3, false)
	if got.Parse != first.Summary(60, 3, false).Parse || got.Parse.Failed != 1 || got.Total != 3 || got.Recent[2].Path != "/item/4" {
		t.Fatal("恢复后统计或窗口不完整", got)
	}
	// 补完残行并追加两个请求，形成新检查点；下一次重启仍能恢复。
	write(content + "\n" + line(8) + "\n" + mkLogLine("192.0.2.1", "/live", second.startedAt) + "\n")
	second.tailLogs()
	if second.count != 9 || len(ch) != 1 || (<-ch).Path != "/live" || second.parse[path].total != 3 {
		t.Fatal("增量计数、残行或实时分界错误")
	}
	third := replayService(dir, 3)
	third.tailLogs()
	if third.replay[path].verified <= second.replay[path].verified || third.count != 9 || third.parse[path].total != 10 {
		t.Fatal("增量检查点未推进")
	}
	if last := third.Summary(60, 3, false).Recent; len(last) != 3 || last[2].Path != "/item/7" {
		t.Fatal("重启丢失末尾记录")
	}
}

func TestReplayFallsBack(t *testing.T) {
	for _, tc := range []string{"rewrite", "retained", "truncate", "resize", "corrupt", "future", "invalid-time"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "access.log")
			now := time.Now()
			line := mkLogLine("192.0.2.1", "/old", now.Add(-time.Hour)) + "\n"
			data := strings.Repeat(line, 6)
			if tc == "future" {
				data = mkLogLine("192.0.2.1", "/live", now.Add(time.Hour)) + "\n" + data
			}
			if tc == "invalid-time" {
				data = strings.Replace(data, now.Add(-time.Hour).Format("02/Jan/2006:15:04:05 -0700"), "unknown", 1)
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			first := replayService(dir, 3)
			first.tailLogs()
			size := 3
			switch tc {
			case "rewrite":
				data = strings.Replace(data, "/old", "/new", 1)
			case "retained":
				data = data[:len(line)*3] + strings.Repeat("x", len(line)*3)
			case "truncate":
				data = line
			case "resize":
				size = 5
			case "corrupt":
				if err := os.WriteFile(first.replay[path].path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			s := replayService(dir, size)
			ch, cancel := s.Subscribe()
			defer cancel()
			s.tailLogs()
			if s.replay[path].verified != 0 || s.count != int64(strings.Count(data, "\n")) {
				t.Fatal("本应回退完整解析", tc, s.count)
			}
			if (tc == "future" || tc == "invalid-time") && len(ch) != 1 {
				t.Fatal("实时记录被跳过")
			}
		})
	}
}

func BenchmarkRestartLog(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "access.log")
	line := mkLogLine("192.0.2.1", "/path", time.Now().Add(-time.Hour)) + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 200000)), 0600); err != nil {
		b.Fatal(err)
	}
	for _, resume := range []bool{false, true} {
		b.Run(fmt.Sprintf("verified=%t", resume), func(b *testing.B) {
			b.ReportAllocs()
			seed := replayService(dir, 20000)
			seed.tailLogs()
			for b.Loop() {
				s := replayService(dir, 20000)
				if !resume {
					s.cfg.DataDir = ""
				}
				s.tailLogs()
				if s.count != 200000 || (resume && s.replay[path].verified == 0) {
					b.Fatal(s.count)
				}
			}
		})
	}
}
