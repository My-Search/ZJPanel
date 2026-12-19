package backup

import (
	"reflect"
	"testing"
)

// TestScopeDefaultsAndNormalize 从未保存过默认全选；保存时剔除未知项、去重并按固定顺序输出。
func TestScopeDefaultsAndNormalize(t *testing.T) {
	s := New(testConfig(t.TempDir()), testScheduleDB(t), nil, nil, nil)

	if got := s.ScopeView().Items; !reflect.DeepEqual(got, AllItems) {
		t.Fatalf("未保存过应默认全选，实际=%v", got)
	}

	v, err := s.SaveScope(ScopeConfig{Items: []string{ItemNginx, "unknown", ItemDatabase, ItemNginx}})
	if err != nil {
		t.Fatalf("保存范围失败: %v", err)
	}
	want := []string{ItemDatabase, ItemNginx}
	if !reflect.DeepEqual(v.Items, want) {
		t.Fatalf("归一结果异常: got=%v want=%v", v.Items, want)
	}
}

// TestScopePersistsAcrossReload 取消勾选后重新加载服务（模拟页面刷新/进程重启）仍保留原选择。
func TestScopePersistsAcrossReload(t *testing.T) {
	db := testScheduleDB(t)
	s := New(testConfig(t.TempDir()), db, nil, nil, nil)
	if _, err := s.SaveScope(ScopeConfig{Items: []string{ItemDatabase, ItemPlugins}}); err != nil {
		t.Fatalf("保存范围失败: %v", err)
	}

	reloaded := New(testConfig(t.TempDir()), db, nil, nil, nil)
	want := []string{ItemDatabase, ItemPlugins}
	if got := reloaded.ScopeView().Items; !reflect.DeepEqual(got, want) {
		t.Fatalf("刷新后范围丢失: got=%v want=%v", got, want)
	}
}

// TestScopeAllowsExplicitEmpty 用户取消全部勾选时应原样保存为空，而不是被回退成全选。
func TestScopeAllowsExplicitEmpty(t *testing.T) {
	db := testScheduleDB(t)
	s := New(testConfig(t.TempDir()), db, nil, nil, nil)
	v, err := s.SaveScope(ScopeConfig{Items: []string{}})
	if err != nil {
		t.Fatalf("保存空范围失败: %v", err)
	}
	if len(v.Items) != 0 {
		t.Fatalf("显式空范围不应回退全选: %v", v.Items)
	}
	reloaded := New(testConfig(t.TempDir()), db, nil, nil, nil)
	if got := reloaded.ScopeView().Items; len(got) != 0 {
		t.Fatalf("刷新后空范围应保持为空: %v", got)
	}
}