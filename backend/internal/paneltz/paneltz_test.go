package paneltz

import (
	"testing"
	"time"
	_ "time/tzdata" // 测试机/CI 未必安装系统 tzdata，内嵌一份保证可解析
)

func TestSetValidatesAndNotifies(t *testing.T) {
	orig := Current()
	t.Cleanup(func() { current.Store(orig) })

	var fired []string
	cancel := Subscribe(func(loc *time.Location) { fired = append(fired, loc.String()) })
	defer cancel()

	if err := Set("Asia/Shanghai"); err != nil {
		t.Fatalf("Set(Asia/Shanghai) err = %v", err)
	}
	if got := Current().String(); got != "Asia/Shanghai" {
		t.Fatalf("Current() = %q, want Asia/Shanghai", got)
	}
	if len(fired) != 1 || fired[0] != "Asia/Shanghai" {
		t.Fatalf("subscribe fired = %v, want [Asia/Shanghai]", fired)
	}

	// 相同时区不重复通知（避免设置页重复保存触发 cron 重建）。
	if err := Set("Asia/Shanghai"); err != nil {
		t.Fatalf("Set again err = %v", err)
	}
	if len(fired) != 1 {
		t.Fatalf("subscribe fired = %v, want still 1", fired)
	}

	// 非法名称不改动当前值，也不通知。
	if err := Set("Mars/Olympus"); err == nil {
		t.Fatal("Set(Mars/Olympus) expected error")
	}
	if got := Current().String(); got != "Asia/Shanghai" {
		t.Fatalf("Current() after invalid Set = %q, want Asia/Shanghai", got)
	}
	if len(fired) != 1 {
		t.Fatalf("subscribe fired = %v, want still 1", fired)
	}
}

func TestIsKnown(t *testing.T) {
	if !IsKnown("UTC") || !IsKnown("Asia/Shanghai") {
		t.Fatal("valid IANA names should be known")
	}
	if IsKnown("") || IsKnown("Not/AZone") {
		t.Fatal("empty or invalid names must be rejected")
	}
}

func TestSubscribeCancel(t *testing.T) {
	orig := Current()
	t.Cleanup(func() { current.Store(orig) })

	calls := 0
	cancel := Subscribe(func(*time.Location) { calls++ })
	cancel()
	if err := Set("Europe/London"); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("callback after cancel called %d times", calls)
	}
}
