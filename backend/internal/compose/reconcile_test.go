package compose

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

func reconcileTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:reconcile_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, derr := db.DB(); derr == nil {
			_ = sqlDB.Close()
		}
	})
	if err := db.AutoMigrate(&model.ComposeProject{}, &model.Site{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return db
}

// 「一切安好」：有容器在运行（running/paused/restarting）→ 正常；
// 容器全部停止或没有容器 → 停用；只回显真正变化的应用。
func TestReconcileAllGoodByContainers(t *testing.T) {
	db := reconcileTestDB(t)
	projects := []model.ComposeProject{
		{Name: "keep-normal", Dir: "/tmp/a"},                   // 一运行一停止 → 维持正常
		{Name: "to-disabled", Dir: "/tmp/b"},                   // 容器全停，当前正常
		{Name: "to-normal", Dir: "/tmp/c", Disabled: true},     // 有容器运行，当前停用
		{Name: "keep-disabled", Dir: "/tmp/d", Disabled: true}, // 全停，当前停用
		{Name: "no-containers", Dir: "/tmp/e"},                 // 没有容器 → 停用
	}
	for i := range projects {
		if err := db.Create(&projects[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	containers := []ContainerStatus{
		{Project: "keep-normal", Dir: "/tmp/a", Name: "/a-web-1", State: "running"},
		{Project: "keep-normal", Dir: "/tmp/a", Name: "/a-db-1", State: "exited"},
		{Project: "to-disabled", Dir: "/tmp/b", Name: "/b-web-1", State: "exited"},
		{Project: "to-disabled", Dir: "/tmp/b", Name: "/b-db-1", State: "dead"},
		{Project: "to-normal", Dir: "/tmp/c", Name: "/c-web-1", State: "paused"},
		{Project: "keep-disabled", Dir: "/tmp/d", Name: "/d-web-1", State: "created"},
	}
	s := &Service{db: db, cfg: nil, containerStatus: func() ([]ContainerStatus, error) {
		return containers, nil
	}}
	res, err := s.ReconcileAllGood()
	if err != nil {
		t.Fatal(err)
	}
	if res.Apps != 5 || res.CheckedContainers != len(containers) {
		t.Fatalf("覆盖统计异常: %+v", res)
	}
	if len(res.Changes) != 3 {
		t.Fatalf("变化数应为 3，实际 %+v", res.Changes)
	}
	if res.NormalToDisabled != 2 || res.DisabledToNormal != 1 {
		t.Fatalf("方向统计异常: %+v", res)
	}
	got := map[string]AppStatusChange{}
	for _, c := range res.Changes {
		got[c.Name] = c
	}
	if c := got["to-disabled"]; c.From != "正常" || c.To != "停用" || c.Containers != 2 || c.Running != 0 {
		t.Fatalf("b 判定错误: %+v", c)
	}
	if c := got["to-normal"]; c.From != "停用" || c.To != "正常" || c.Containers != 1 || c.Running != 1 {
		t.Fatalf("c 判定错误: %+v", c)
	}
	if c := got["no-containers"]; c.From != "正常" || c.To != "停用" || c.Containers != 0 || c.Running != 0 {
		t.Fatalf("无容器应用应判停用: %+v", c)
	}

	var reloaded []model.ComposeProject
	if err := db.Order("id").Find(&reloaded).Error; err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, false, true, true}
	for i, w := range want {
		if reloaded[i].Disabled != w {
			t.Fatalf("应用 %s 停用状态应为 %v: %+v", reloaded[i].Name, w, reloaded[i])
		}
	}
}

// containerUp：暂停/重启中不算彻底 down；exited/dead/created 才算停。
func TestContainerUp(t *testing.T) {
	cases := map[string]bool{
		"running": true, "paused": true, "restarting": true, "Running": true,
		"exited": false, "dead": false, "created": false, "removing": false, "": false,
	}
	for state, want := range cases {
		if got := containerUp(state); got != want {
			t.Errorf("containerUp(%q) = %v, want %v", state, got, want)
		}
	}
}

// 容器状态来源不可用（Docker 未连接）时必须报错，不能把所有应用误判为停用。
func TestReconcileAllGoodRequiresContainers(t *testing.T) {
	db := reconcileTestDB(t)
	s := &Service{db: db}
	if _, err := s.ReconcileAllGood(); err == nil {
		t.Fatal("缺少容器状态来源时应报错")
	}
	s.containerStatus = func() ([]ContainerStatus, error) {
		return nil, errors.New("docker unavailable")
	}
	if _, err := s.ReconcileAllGood(); err == nil {
		t.Fatal("容器状态来源失败时应报错")
	}
}
