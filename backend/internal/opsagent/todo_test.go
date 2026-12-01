package opsagent

import (
	"context"
	"testing"

	"zjpanel/backend/internal/model"
)

// todo_write 全量覆盖、补全 id、状态归一化并持久化到会话。
func TestTodoWrite(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}
	sess := model.OpsAgentSession{Title: "t", Status: "running", DefenseMode: ModeAuto}
	if err := db.Create(&sess).Error; err != nil {
		t.Fatalf("建会话失败: %v", err)
	}

	s.dispatch(context.Background(), &sess, llmCall("c1", "todo_write", `{"todos":[
		{"content":"检查磁盘","status":"in_progress"},
		{"content":"清理日志","status":"pending"}]}`))

	items, err := s.TodoItems(sess.ID)
	if err != nil {
		t.Fatalf("读取清单失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("清单项数应为 2，实际 %d: %+v", len(items), items)
	}
	if items[0].ID != "t1" || items[0].Status != TodoInProgress || items[1].ID != "t2" || items[1].Status != TodoPending {
		t.Fatalf("清单归一化不符合预期: %+v", items)
	}

	// 全量覆盖：第二项完成、新增一项；已有 id 保持不变
	s.dispatch(context.Background(), &sess, llmCall("c2", "todo_write", `{"todos":[
		{"id":"t1","content":"检查磁盘","status":"completed"},
		{"id":"t2","content":"清理日志","status":"completed"},
		{"id":"t3","content":"复核磁盘水位","status":"in_progress"}]}`))
	items, _ = s.TodoItems(sess.ID)
	if len(items) != 3 || items[2].ID != "t3" || items[2].Status != TodoInProgress {
		t.Fatalf("覆盖更新不符合预期: %+v", items)
	}

	// 空数组=清空
	s.dispatch(context.Background(), &sess, llmCall("c3", "todo_write", `{"todos":[]}`))
	items, _ = s.TodoItems(sess.ID)
	if len(items) != 0 {
		t.Fatalf("清空后应无清单项: %+v", items)
	}
}
