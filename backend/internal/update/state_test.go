package update

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/pkg"
)

// 状态机落盘 + 重启后读回：这是"更新过程中进程被替换，页面仍能看到结果"的基础。
func TestStatePersistAndReload(t *testing.T) {
	cfg := &pkg.Config{DataDir: t.TempDir()}
	s := New(cfg)
	if s.State() != stateIdle {
		t.Fatalf("初始状态应为 idle，实际 %q", s.State())
	}
	s.setPhase("拉取镜像 x", "0.1.9.0")

	reloaded := New(cfg)
	if reloaded.State() != stateRunning {
		t.Fatalf("重新加载后应为 running，实际 %q", reloaded.State())
	}
	st := reloaded.Status(false) // 未登录也要能读到运行中的版本
	if st["target"] != "0.1.9.0" || st["phase"] != "拉取镜像 x" {
		t.Fatalf("状态字段丢失: %#v", st)
	}
	if st["version"] != CurrentVersion() {
		t.Fatalf("更新中应返回版本，实际 %#v", st)
	}
}

// 未登录且空闲时不暴露版本号（只有更新窗口内才公开）。
func TestStatusHidesVersionWhenIdleAnon(t *testing.T) {
	s := New(&pkg.Config{DataDir: t.TempDir()})
	if v, ok := s.Status(false)["version"]; ok {
		t.Fatalf("匿名空闲不应返回版本号，实际 %v", v)
	}
	if _, ok := s.Status(true)["version"]; !ok {
		t.Fatal("已登录应返回版本号")
	}
}

// OnBoot 按"运行版本 == 目标版本"结算上次更新（唯一可信判据）。
func TestOnBootReconcile(t *testing.T) {
	cfg := &pkg.Config{DataDir: t.TempDir()}

	ok := New(cfg)
	ok.setState(stateRunning, "重启中", CurrentVersion())
	ok.OnBoot()
	if ok.State() != stateDone {
		t.Fatalf("版本一致应结算为 done，实际 %q（%s）", ok.State(), ok.Status(false)["error"])
	}

	bad := New(cfg)
	bad.setState(stateRunning, "重启中", "99.99.99.99")
	bad.OnBoot()
	st := bad.Status(false)
	if st["state"] != stateFailed {
		t.Fatalf("版本不一致应结算为 failed，实际 %#v", st)
	}
	if msg, _ := st["error"].(string); !strings.Contains(msg, "99.99.99.99") {
		t.Fatalf("失败原因应包含目标版本，实际 %q", msg)
	}

	// 旧进程在容器即将停止的窗口里抢先写了 failed，但新容器实际已是目标版本：按事实纠正
	selfHeal := New(cfg)
	selfHeal.setState(stateFailed, "", CurrentVersion())
	selfHeal.markFailed("旧进程误报")
	selfHeal.OnBoot()
	if selfHeal.State() != stateDone {
		t.Fatalf("版本事实应纠正为 done，实际 %q", selfHeal.State())
	}
}

func TestBeginRejectsConcurrentApply(t *testing.T) {
	s := New(&pkg.Config{DataDir: t.TempDir()})
	if !s.begin() {
		t.Fatal("首次更新应当开始")
	}
	if s.begin() {
		t.Fatal("运行中不应允许重复开始")
	}
	s.markFailed("boom")
	if !s.begin() {
		t.Fatal("失败后应允许重试")
	}
}

// 启动时旧的“已更新到 x”记录已不反映当前版本（如之后用 update.sh 升到其它版本）：应清掉，避免误报。
func TestOnBootClearsStaleDone(t *testing.T) {
	cfg := &pkg.Config{DataDir: t.TempDir()}
	New(cfg).markDone("0.0.0.1")
	New(cfg).OnBoot()
	if got := New(cfg).State(); got != stateIdle {
		t.Fatalf("过期的 done 记录应清为 idle，实际 %q", got)
	}
}

func TestAckResetsState(t *testing.T) {
	s := New(&pkg.Config{DataDir: t.TempDir()})
	s.markDone("1.2.3")
	s.Ack()
	if s.State() != stateIdle {
		t.Fatalf("ack 后应为 idle，实际 %q", s.State())
	}
	s.setState(stateRunning, "拉取", "1.2.4")
	s.Ack()
	if s.State() != stateRunning {
		t.Fatal("运行中不应被 ack 清除")
	}
}

func TestSameVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.1.8.1", "v0.1.8.1", true},
		{" v0.1.8.1 ", "0.1.8.1", true},
		{"0.1.8.0", "0.1.8.1", false},
		{"dev", "0.1.8.1", false},
		{"", "0.1.8.1", false},
	}
	for _, c := range cases {
		if got := sameVersion(c.a, c.b); got != c.want {
			t.Errorf("sameVersion(%q,%q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}