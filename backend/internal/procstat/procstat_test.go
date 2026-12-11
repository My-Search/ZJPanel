package procstat

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestNormalizeQuery(t *testing.T) {
	q := normalizeQuery(Query{})
	if q.Sort != "cpu" || q.Limit != 200 {
		t.Fatalf("默认值错误: %+v", q)
	}
	q = normalizeQuery(Query{Sort: "bogus", Limit: 9999, Search: "  Go  "})
	if q.Sort != "cpu" || q.Limit != 1000 || q.Search != "go" {
		t.Fatalf("归一化错误: %+v", q)
	}
}

func TestCompareAndFilter(t *testing.T) {
	a := Info{PID: 1, Name: "alpha", CPU: 10, RSS: 1}
	b := Info{PID: 2, Name: "beta", CPU: 20, RSS: 2}
	if compare(a, b, "cpu") >= 0 || compare(b, a, "cpu") <= 0 {
		t.Fatal("CPU 比较方向错误")
	}
	if compare(a, b, "mem") >= 0 || compare(b, a, "mem") <= 0 {
		t.Fatal("内存比较方向错误")
	}
	if compare(a, b, "pid") >= 0 {
		t.Fatal("PID 比较方向错误")
	}
	if !a.matches("1") || !a.matches("alpha") {
		t.Fatal("PID/名称匹配错误")
	}
	lst := buildList([]Info{a, b}, Query{Sort: "cpu", Desc: true, Limit: 10, Search: "beta"}, time.Now(), 1, 0, true, true)
	if lst.Total != 1 || lst.All != 2 || len(lst.Processes) != 1 || lst.Processes[0].Name != "beta" {
		t.Fatalf("搜索过滤错误: %+v", lst)
	}
	if empty := buildList([]Info{a, b}, Query{Sort: "cpu", Desc: true, Limit: 10, Search: "不存在"}, time.Now(), 1, 0, true, true); empty.Total != 0 {
		t.Fatal("无匹配时 total 应为 0")
	}
}

// TestIsolatedFromPIDNamespace 覆盖容器内三种信号与「宿主机直跑」的负例。
func TestIsolatedFromPIDNamespace(t *testing.T) {
	const hostStatus = "Name:\tzjpanel\nPid:\t4242\nNSpid:\t4242\n"
	cases := []struct {
		name     string
		pid      int
		status   string
		pid1Comm string
		selfName string
		want     bool
	}{
		// 容器默认：面板就是 PID 1，NSpid 只有一层（容器自己挂的 procfs）
		{"container as pid1", 1, "NSpid:\t1\n", "zjpanel", "zjpanel", true},
		// PID 1 是 tini，面板是子进程，NSpid 仍单层
		{"tini as init", 37, "NSpid:\t37\n", "tini", "zjpanel", true},
		// /proc 由宿主机挂载：NSpid 多层
		{"nested nspid", 37, "NSpid:\t37\t28471\n", "systemd", "zjpanel", true},
		// 宿主机直跑
		{"host systemd", 4242, hostStatus, "systemd", "zjpanel", false},
		// 容器 init 是别的进程名（如 supervisord）且不在代理名单：不误报
		{"unknown init", 4242, hostStatus, "supervisord", "zjpanel", false},
		// 读不到 /proc/1（Windows 或受限）：不报
		{"no proc", 4242, "", "", "zjpanel", false},
	}
	for _, c := range cases {
		if got := isolatedFromPIDNamespace(c.pid, c.status, c.pid1Comm, c.selfName); got != c.want {
			t.Errorf("%s: 期望 %v，实际 %v", c.name, c.want, got)
		}
	}
}

// TestCollect 真机采样：不依赖平台内部实现，只验证列表结构、分页与按自身 PID 过滤。
func TestCollect(t *testing.T) {
	c := NewCollector()
	self := int32(os.Getpid())

	lst, err := c.Collect(context.Background(), Query{Sort: "cpu", Desc: true, Limit: 30})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if lst.All == 0 || len(lst.Processes) == 0 || lst.CPUCount == 0 {
		t.Fatalf("采集结果异常: all=%d shown=%d cores=%d", lst.All, len(lst.Processes), lst.CPUCount)
	}
	if len(lst.Processes) > 30 {
		t.Fatalf("limit 未生效: %d", len(lst.Processes))
	}
	for _, p := range lst.Processes {
		if p.PID <= 0 {
			t.Fatalf("出现非法的 PID: %+v", p)
		}
	}

	// 第二次采样走「两次采集差值」分支，不能 panic，并应能按 PID 搜索到自身。
	time.Sleep(1000 * time.Millisecond)
	filtered, err := c.Collect(context.Background(), Query{Sort: "pid", Desc: true, Limit: 500, Search: strconv.Itoa(int(self))})
	if err != nil {
		t.Fatalf("二次采集失败: %v", err)
	}
	found := false
	var selfInfo Info
	for _, p := range filtered.Processes {
		if p.PID == self {
			found = true
			selfInfo = p
			break
		}
	}
	if !found {
		t.Fatalf("按自身 PID %d 搜索不到进程", self)
	}
	// 速率字段只能是非负值；磁盘读写走各平台进程 I/O 计数器，Windows/macOS/Linux 都应可采。
	if selfInfo.NetIn < 0 || selfInfo.NetOut < 0 || selfInfo.DiskRead < 0 || selfInfo.DiskWrite < 0 {
		t.Fatalf("速率出现负值: %+v", selfInfo)
	}
	t.Logf("self=%d netSupported=%v netIn=%.0fB/s netOut=%.0fB/s diskRead=%.0fB/s diskWrite=%.0fB/s",
		self, filtered.NetSupported, selfInfo.NetIn, selfInfo.NetOut, selfInfo.DiskRead, selfInfo.DiskWrite)
}
