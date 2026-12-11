package opsagent

import (
	"testing"

	"zjpanel/backend/internal/model"
)

func newDraftTestService(t *testing.T) *Service {
	t.Helper()
	db := testDB(t)
	return &Service{db: db, runs: map[uint]*sessionRun{}}
}

func newDraftTestSession(t *testing.T, s *Service) *model.OpsAgentSession {
	t.Helper()
	sess, err := s.CreateSession("暂存测试", "manual", nil, "user", "开始", "observe")
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	return sess
}

// 暂存的基本生命周期：存 → 列 → 删。
func TestDraftSaveListDelete(t *testing.T) {
	s := newDraftTestService(t)
	sess := newDraftTestSession(t, s)

	d, err := s.SaveDraft(sess.ID, "  待改的任务  ", nil, nil)
	if err != nil {
		t.Fatalf("保存暂存失败: %v", err)
	}
	if d.Content != "待改的任务" {
		t.Fatalf("暂存内容未去空白: %q", d.Content)
	}
	list := s.ListDrafts(sess.ID)
	if len(list) != 1 || list[0].ID != d.ID {
		t.Fatalf("暂存列表不正确: %+v", list)
	}

	if err := s.DeleteDraft(sess.ID, d.ID); err != nil {
		t.Fatalf("删除暂存失败: %v", err)
	}
	if got := s.ListDrafts(sess.ID); len(got) != 0 {
		t.Fatalf("删除后仍有暂存: %+v", got)
	}
	// 删第二次应当是「不存在」，不能静默成功（否则前端无法给出提示）
	if err := s.DeleteDraft(sess.ID, d.ID); err == nil {
		t.Fatal("重复删除应当报错")
	}
}

// 空内容不应产生空暂存。
func TestDraftEmptyRejected(t *testing.T) {
	s := newDraftTestService(t)
	sess := newDraftTestSession(t, s)
	d, err := s.SaveDraft(sess.ID, "   ", nil, nil)
	if err != nil || d != nil {
		t.Fatalf("空内容应被忽略: draft=%+v err=%v", d, err)
	}
}

// 编辑排队消息：排队项被删掉、内容带回，输入框原内容进暂存区（不丢、不需要确认框）。
func TestRecallQueuedStashesComposer(t *testing.T) {
	s := newDraftTestService(t)
	sess := newDraftTestSession(t, s)

	queued := model.OpsAgentQueueItem{SessionID: sess.ID, Content: "排队中的任务"}
	if err := s.db.Create(&queued).Error; err != nil {
		t.Fatal(err)
	}

	item, stash, err := s.RecallQueued(sess.ID, queued.ID, "输入框里的草稿", nil, nil)
	if err != nil {
		t.Fatalf("收回排队消息失败: %v", err)
	}
	if item.ID != queued.ID || item.Content != "排队中的任务" {
		t.Fatalf("收回内容不正确: %+v", item)
	}
	if stash == nil || stash.Content != "输入框里的草稿" {
		t.Fatalf("输入框内容未进暂存: %+v", stash)
	}
	if got := s.ListQueue(sess.ID); len(got) != 0 {
		t.Fatalf("排队项未删除: %+v", got)
	}
	list := s.ListDrafts(sess.ID)
	if len(list) != 1 || list[0].Content != "输入框里的草稿" {
		t.Fatalf("暂存列表不正确: %+v", list)
	}

	// 输入框为空时编辑：不产生空暂存
	queued2 := model.OpsAgentQueueItem{SessionID: sess.ID, Content: "第二条"}
	if err := s.db.Create(&queued2).Error; err != nil {
		t.Fatal(err)
	}
	if _, stash2, err := s.RecallQueued(sess.ID, queued2.ID, "", nil, nil); err != nil || stash2 != nil {
		t.Fatalf("空输入框不应生成暂存: stash=%+v err=%v", stash2, err)
	}
	if got := s.ListDrafts(sess.ID); len(got) != 1 {
		t.Fatalf("暂存数量不正确: %+v", got)
	}
}

// 点回暂存：暂存项删除并带回内容，输入框原内容进暂存区。
func TestRestoreDraftStashesComposer(t *testing.T) {
	s := newDraftTestService(t)
	sess := newDraftTestSession(t, s)

	d, err := s.SaveDraft(sess.ID, "暂存里的任务", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	restored, stash, err := s.RestoreDraft(sess.ID, d.ID, "当前正在写的", nil, nil)
	if err != nil {
		t.Fatalf("恢复暂存失败: %v", err)
	}
	if restored.ID != d.ID || restored.Content != "暂存里的任务" {
		t.Fatalf("恢复内容不正确: %+v", restored)
	}
	if stash == nil || stash.Content != "当前正在写的" {
		t.Fatalf("输入框内容未进暂存: %+v", stash)
	}
	list := s.ListDrafts(sess.ID)
	if len(list) != 1 || list[0].Content != "当前正在写的" {
		t.Fatalf("恢复后暂存列表不正确: %+v", list)
	}
	if _, _, err := s.RestoreDraft(sess.ID, d.ID, "", nil, nil); err == nil {
		t.Fatal("重复恢复应当报错")
	}
}

// 暂存有上限，防止把输入框当消息仓库无限堆积。
func TestDraftLimit(t *testing.T) {
	s := newDraftTestService(t)
	sess := newDraftTestSession(t, s)
	for i := 0; i < maxDraftsPerSession; i++ {
		if _, err := s.SaveDraft(sess.ID, "暂存内容", nil, nil); err != nil {
			t.Fatalf("第 %d 条暂存失败: %v", i+1, err)
		}
	}
	if _, err := s.SaveDraft(sess.ID, "超出上限", nil, nil); err == nil {
		t.Fatal("达到上限后应拒绝新暂存")
	}
}

// 删除会话级联清理暂存（否则会残留孤儿行）。
func TestDeleteSessionCascadesDrafts(t *testing.T) {
	s := newDraftTestService(t)
	sess := newDraftTestSession(t, s)
	if _, err := s.SaveDraft(sess.ID, "随会话删除", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(sess.ID); err != nil {
		t.Fatalf("删除会话失败: %v", err)
	}
	var n int64
	s.db.Model(&model.OpsAgentDraft{}).Where("session_id = ?", sess.ID).Count(&n)
	if n != 0 {
		t.Fatalf("会话删除后仍有 %d 条暂存", n)
	}
}
