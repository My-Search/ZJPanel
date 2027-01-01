package opsagent

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

func llmCall(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: name, Arguments: args}
}

func testDB(t *testing.T) *gorm.DB {
	return testDBWithDSN(t, ":memory:")
}

// testDBFile 文件型 SQLite：需要「一个 goroutine 写、另一个 goroutine 轮询读」的测试用它，
// 避免 :memory: 在连接池里每个连接一个独立库导致读不到写入。
func testDBFile(t *testing.T) *gorm.DB {
	return testDBWithDSN(t, filepath.Join(t.TempDir(), "opsagent.db"))
}

func testDBWithDSN(t *testing.T, dsn string) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close() // Windows 下先关闭文件句柄，t.TempDir 清理才不会报占用
		}
	})
	if err := db.AutoMigrate(&model.OpsAgentSession{}, &model.OpsAgentMessage{}, &model.OpsAgentQueueItem{}, &model.OpsAgentDraft{}, &model.OpsAgentAttachment{}, &model.OpsAgentFileChange{}, &model.OpsRun{}, &model.OpsChange{}, &model.OpsIncident{}, &model.OpsSignal{}, &model.PortForward{}, &model.CertTask{}, &model.OpsAgentMemory{}, &model.OpsAgentKnowledge{}, &model.OpsAgentJob{}, &model.Setting{}, &model.Site{}, &model.ComposeProject{}, &model.SshHost{}, &model.AuditLog{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

func TestMessagesFullFetchReturnsLatest(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}
	sess := model.OpsAgentSession{Title: "long", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	if err := db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 250; i++ {
		if err := db.Create(&model.OpsAgentMessage{
			SessionID: sess.ID, Role: "user", Content: fmt.Sprintf("m%d", i),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows := s.Messages(sess.ID, 0, 0, 200)
	if len(rows) != 200 {
		t.Fatalf("全量首屏应取最近 200 条，实际 %d", len(rows))
	}
	if rows[0].Content != "m50" || rows[len(rows)-1].Content != "m249" {
		t.Fatalf("全量首屏应覆盖最新消息，实际首 %q 尾 %q", rows[0].Content, rows[len(rows)-1].Content)
	}
	if rows[0].ID >= rows[len(rows)-1].ID {
		t.Fatalf("全量首屏应按 id 升序返回: %d -> %d", rows[0].ID, rows[len(rows)-1].ID)
	}

	// afterID 增量仍按时间正序，取该 id 之后的一页。
	more := s.Messages(sess.ID, rows[len(rows)-1].ID, 0, 10)
	if len(more) != 0 {
		t.Fatalf("最新消息之后不应再有增量，实际 %d 条", len(more))
	}
}

func TestBuildToolsetFiltering(t *testing.T) {
	// observe 模式必须剔除处置工具；auto 模式始终提供 host_exec；内建记忆工具始终在场。
	reg := mcp.NewRegistry()
	_ = reg.Register(&mcp.Tool{Name: "list_sites", Owner: "core"})
	_ = reg.Register(&mcp.Tool{Name: "host_ban_ip", Owner: "core", Mutating: true})
	s := &Service{reg: reg}

	names := func(tools []agentTool) map[string]bool {
		m := map[string]bool{}
		for _, t := range tools {
			m[t.Name] = true
		}
		return m
	}

	observe := names(s.buildToolset("observe", false, false))
	if observe["host_ban_ip"] {
		t.Fatal("observe 模式不应包含处置工具 host_ban_ip")
	}
	if !observe["list_sites"] || !observe["memory_save"] || !observe["memory_search"] {
		t.Fatal("observe 模式缺少只读/记忆工具")
	}
	if observe["host_exec"] {
		t.Fatal("未开启 AllowSSHExec 不应包含 host_exec")
	}
	// 开了 SSH 执行也必须遵守会话防御模式：仅观察不暴露 host_exec
	if names(s.buildToolset("observe", true, false))["host_exec"] {
		t.Fatal("observe 模式不应包含 host_exec（即使 AllowSSHExec 已开启）")
	}

	auto := names(s.buildToolset("auto", true, false))
	if !auto["host_ban_ip"] || !auto["host_exec"] {
		t.Fatal("auto 模式应包含处置工具与 host_exec")
	}

	// observe 二次拦截：dispatch 对处置类 MCP 工具与 host_exec 直接拒绝
	if got := s.dispatch(context.Background(), &model.OpsAgentSession{DefenseMode: "observe"}, llmCall("c1", "host_ban_ip", "{}")); got != observeBlocked {
		t.Fatalf("observe 拦截失效: %s", got)
	}
	if got := s.dispatch(context.Background(), &model.OpsAgentSession{DefenseMode: "observe"}, llmCall("c2", "host_exec", `{"hostId":1,"command":"id"}`)); got != observeBlocked {
		t.Fatalf("observe 模式 host_exec 未拦截: %s", got)
	}
}

func TestNestedCallToolGating(t *testing.T) {
	db := testDB(t)
	reg := mcp.NewRegistry()
	_ = reg.Register(&mcp.Tool{
		Name: "demo_read", Owner: "demo", Group: "plugin:demo", GroupLabel: "Demo",
		Handler: func(args map[string]any) (string, error) { return `{"ok":true}`, nil },
	})
	_ = reg.Register(&mcp.Tool{
		Name: "demo_write", Owner: "demo", Group: "plugin:demo", GroupLabel: "Demo", Mutating: true,
		Handler: func(args map[string]any) (string, error) { return `{"ok":true}`, nil },
	})
	mcp.RegisterMetaTools(reg)
	s := &Service{db: db, reg: reg}
	sess := &model.OpsAgentSession{DefenseMode: ModeObserve}

	if got := s.dispatch(context.Background(), sess, llmCall("c1", mcp.CallToolName, `{"name":"demo_write"}`)); got != observeBlocked {
		t.Fatalf("observe 模式经 call_tool 调写操作应被拦截，实际: %s", got)
	}
	if got := s.dispatch(context.Background(), sess, llmCall("c2", mcp.CallToolName, `{"name":"demo_read"}`)); got != `{"ok":true}` {
		t.Fatalf("call_tool 调只读工具应成功，实际: %s", got)
	}
	if got := s.dispatch(context.Background(), sess, llmCall("c3", "demo_read", `{}`)); got != `{"ok":true}` {
		t.Fatalf("直调收纳组只读工具应成功执行，实际: %s", got)
	}
	if got := s.dispatch(context.Background(), sess, llmCall("c4", "demo_write", `{}`)); got != observeBlocked {
		t.Fatalf("observe 模式直调收纳组写工具也应被拦截，实际: %s", got)
	}
	for _, tool := range s.buildToolset(ModeAuto, false, false) {
		if tool.Group != "" {
			t.Fatalf("初始工具表不应包含收纳组工具: %s", tool.Name)
		}
	}
}

func TestExtMCPManageToolGating(t *testing.T) {
	reg := mcp.NewRegistry()
	db := testDB(t)
	p := extmcp.New(db, pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef")), t.TempDir())
	s := &Service{db: db, reg: reg, ext: p}
	names := func(tools []agentTool) map[string]bool {
		m := map[string]bool{}
		for _, x := range tools {
			m[x.Name] = true
		}
		return m
	}
	observe := names(s.buildToolset("observe", false, false))
	if !observe["extmcp_list"] || observe["extmcp_import"] || observe["extmcp_remove"] || observe["extmcp_sync"] {
		t.Fatal("observe 只应暴露 extmcp_list")
	}
	confirm := names(s.buildToolset("confirm", false, false))
	if !confirm["extmcp_import"] || !confirm["extmcp_remove"] || !confirm["extmcp_sync"] {
		t.Fatal("confirm 应暴露全部 MCP 管理工具")
	}
	background := names(s.buildToolset("confirm", false, true))
	if !background["extmcp_list"] || background["extmcp_import"] || background["extmcp_remove"] || background["extmcp_sync"] {
		t.Fatal("后台会话不应暴露 MCP 管理处置工具")
	}
	// 确认门控查表必须包含处置类管理工具，否则重启后确认单报「工具不存在」
	if !names(s.buildToolsetUnfiltered())["extmcp_import"] {
		t.Fatal("buildToolsetUnfiltered 缺少 extmcp_import")
	}
}

// 防御模式是会话级属性：创建时显式指定，非法/空回落默认；空闲可切换，运行中锁定。
func TestSessionDefenseMode(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}

	sess, err := s.CreateSession("t", "manual", nil, "user", "", ModeConfirm)
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	if sess.DefenseMode != ModeConfirm {
		t.Fatalf("会话应记录显式模式 confirm，实际 %s", sess.DefenseMode)
	}
	fallback, _ := s.CreateSession("t2", "manual", nil, "user", "", "")
	if fallback.DefenseMode != ModeObserve {
		t.Fatalf("空模式应回落默认 observe，实际 %s", fallback.DefenseMode)
	}

	if err := s.SetDefenseMode(sess.ID, ModeAuto); err != nil {
		t.Fatalf("空闲会话切换模式失败: %v", err)
	}
	var got model.OpsAgentSession
	db.First(&got, sess.ID)
	if got.DefenseMode != ModeAuto {
		t.Fatalf("模式未落库: %s", got.DefenseMode)
	}

	db.Model(&model.OpsAgentSession{}).Where("id = ?", sess.ID).Update("status", "running")
	if err := s.SetDefenseMode(sess.ID, ModeObserve); err == nil {
		t.Fatal("运行中会话不应允许切换防御模式")
	}
	if err := s.SetDefenseMode(sess.ID, "bad"); err == nil {
		t.Fatal("非法防御模式应被拒绝")
	}
}

// 构建上下文：pending 工具行必须补「未执行」答案，保证 assistant(tool_calls)→tool 协议完整。
func TestBuildContextPending(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}
	sess := model.OpsAgentSession{Title: "t", Status: "interrupted", DefenseMode: "observe"}
	db.Create(&sess)
	db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("call_1", "host_ban_ip", "{}")})})
	db.Create(&model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", Content: "等待用户确认该操作…", Meta: metaPendingJSON("call_1"), ToolName: "host_ban_ip"})

	msgs := s.buildContext(&sess, nil, nil)
	if len(msgs) != 3 { // system + assistant + tool
		t.Fatalf("消息数错误: %d", len(msgs))
	}
	toolMsg := msgs[2]
	if toolMsg.Role != "tool" || toolMsg.Content == "等待用户确认该操作…" {
		t.Fatalf("pending 行未补答案: %+v", toolMsg)
	}
	if toolMsg.ToolCallID != "call_1" {
		t.Fatalf("callId 丢失: %+v", toolMsg)
	}
	assistant := msgs[1]
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].Name != "host_ban_ip" {
		t.Fatalf("assistant toolCalls 重建失败: %+v", assistant)
	}
}
