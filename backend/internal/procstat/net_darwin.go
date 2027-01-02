//go:build darwin

package procstat

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/pkg"
)

// macOS 按进程网络字节：采样系统自带 nettop（-P 只列进程，-J 只取收发字节）。
// nettop 输出的是进程累计字节，逐轮差分得到速率；数值可能是
// "12345"（原始字节）或 "1.2 MiB"（人类可读），解析两种形态都兼容。
// 需要 root 才能看到其它用户的进程，Agent 以 LaunchDaemon(root) 运行天然满足。

const (
	nettopMinInterval = 2 * time.Second // 两次真正执行 nettop 的最小间隔
	nettopTimeout     = 5 * time.Second
)

type darwinNetSampler struct {
	mu     sync.Mutex
	prev   map[int32]netCounter // 上一轮 nettop 累计
	acc    map[int32]netCounter // 本次会话累计
	lastAt time.Time
	lastOK bool
	last   map[int32]netCounter
}

func newNetSampler() netSampler {
	return &darwinNetSampler{prev: map[int32]netCounter{}, acc: map[int32]netCounter{}}
}

func (s *darwinNetSampler) Close() {}

func (s *darwinNetSampler) Sample(pids []int32) (map[int32]netCounter, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.lastAt.IsZero() && time.Since(s.lastAt) < nettopMinInterval {
		return copyCounters(s.last, pids), s.lastOK
	}
	rows, ok := sampleNettop()
	s.lastAt = time.Now()
	if !ok {
		s.lastOK = false
		s.last = nil
		return nil, false
	}
	s.lastOK = true

	keep := make(map[int32]netCounter, len(pids))
	for _, pid := range pids {
		keep[pid] = s.acc[pid]
	}
	for pid, cur := range rows {
		if old, ok := s.prev[pid]; ok && cur.in >= old.in && cur.out >= old.out {
			k := keep[pid]
			k.in += cur.in - old.in
			k.out += cur.out - old.out
			keep[pid] = k
		}
	}
	s.prev = rows
	s.acc = keep
	s.last = keep
	return copyCounters(keep, pids), true
}

func copyCounters(src map[int32]netCounter, pids []int32) map[int32]netCounter {
	out := make(map[int32]netCounter, len(pids))
	for _, pid := range pids {
		out[pid] = src[pid]
	}
	return out
}

// sampleNettop 执行一次 nettop 并解析成 PID → 累计收发字节。
func sampleNettop() (map[int32]netCounter, bool) {
	path, err := exec.LookPath("nettop")
	if err != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), nettopTimeout)
	defer cancel()
	cmd := pkg.CommandContext(ctx, path, "-P", "-x", "-l", "1", "-J", "bytes_in,bytes_out")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return parseNettop(string(out))
}

// parseNettop 解析 nettop 的表格输出。行格式为 "<进程名>.<pid> <bytes_in> <bytes_out>"，
// 进程名可能含空格与点号，故 PID 取首列最后一个点号之后的部分，数值取行尾两个字段
// （兼容 "1.2 MiB" 这种单位单独成列的老版本）。
func parseNettop(out string) (map[int32]netCounter, bool) {
	rows := make(map[int32]netCounter, 64)
	formatOK := false
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if strings.Contains(strings.Join(fields, " "), "bytes_in") {
			formatOK = true // 表头，说明输出格式符合预期
			continue
		}
		pid, ok := pidFromNettopName(fields[0])
		if !ok {
			continue
		}
		in, o, ok := lastTwoByteValues(fields[1:])
		if !ok {
			continue
		}
		rows[pid] = netCounter{in: in, out: o}
		formatOK = true
	}
	return rows, formatOK
}

func pidFromNettopName(name string) (int32, bool) {
	i := strings.LastIndexByte(name, '.')
	if i < 0 || i == len(name)-1 {
		return 0, false
	}
	n, err := strconv.ParseInt(name[i+1:], 10, 32)
	if err != nil || n <= 0 {
		return 0, false
	}
	return int32(n), true
}

// lastTwoByteValues 从右往左取两个带单位的字节数：靠右的是上传(bytes_out)，
// 靠左的是下载(bytes_in)。兼容三种写法："12345"、"1.2K"、"1.2 MiB"（单位单独一列）。
func lastTwoByteValues(fields []string) (in, out uint64, ok bool) {
	vals := make([]uint64, 0, 2)
	for i := len(fields) - 1; i >= 0 && len(vals) < 2; {
		if v, ok := parseNettopBytes(fields[i], ""); ok {
			vals = append(vals, v)
			i--
			continue
		}
		// 当前字段是纯单位（"MiB"），数值在前一个字段。
		if i-1 >= 0 {
			if _, isUnit := unitMultiplierOK(fields[i]); isUnit {
				if v, ok := parseNettopBytes(fields[i-1], fields[i]); ok {
					vals = append(vals, v)
					i -= 2
					continue
				}
			}
		}
		i--
	}
	if len(vals) < 2 {
		return 0, 0, false
	}
	return vals[1], vals[0], true
}

// parseNettopBytes 解析 "12345" / "1.2K" / "4.5"+"KiB" 形式的字节数。
func parseNettopBytes(num, unit string) (uint64, bool) {
	num = strings.ReplaceAll(num, ",", "")
	unit = strings.TrimSuffix(strings.TrimSpace(unit), "/s")
	num = strings.TrimSuffix(strings.TrimSpace(num), "/s")
	if num == "" {
		return 0, false
	}
	body := num
	mult := float64(1)
	if i := strings.IndexAny(body, "KkMmGgTt"); i > 0 {
		m, ok := unitMultiplierOK(body[i:])
		if !ok {
			return 0, false
		}
		mult = m
		unit = ""
		body = body[:i]
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(body), 64)
	if err != nil || f < 0 {
		return 0, false
	}
	if unit != "" {
		m, ok := unitMultiplierOK(unit)
		if !ok {
			return 0, false // 不是字节单位：说明这是别的列，不能当数值
		}
		mult = m
	}
	return uint64(f * mult), true
}

func unitMultiplier(s string) float64 {
	m, _ := unitMultiplierOK(s)
	return m
}

func unitMultiplierOK(s string) (float64, bool) {
	if s == "" {
		return 1, true
	}
	u := strings.ToUpper(strings.TrimSuffix(s, "B"))
	u = strings.TrimSuffix(u, "I")
	switch u {
	case "K":
		return 1 << 10, true
	case "M":
		return 1 << 20, true
	case "G":
		return 1 << 30, true
	case "T":
		return 1 << 40, true
	}
	return 0, false
}
