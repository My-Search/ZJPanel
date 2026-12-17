package opsagent

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// seedMessage 直接落一条消息（绕过 runner），返回行。
func seedMessage(t *testing.T, s *Service, sessionID uint, role, content string) *model.OpsAgentMessage {
	t.Helper()
	row := &model.OpsAgentMessage{SessionID: sessionID, Role: role, Content: content}
	if err := s.db.Create(row).Error; err != nil {
		t.Fatalf("落消息失败: %v", err)
	}
	return row
}

func mustSession(t *testing.T, s *Service, title string, status string) *model.OpsAgentSession {
	t.Helper()
	sess := &model.OpsAgentSession{Title: title, Status: status, Source: "manual", DefenseMode: ModeAuto}
	if err := s.db.Create(sess).Error; err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	return sess
}

// 回退：截断回退点之后的消息/排队/文件变更，并生成含完整参数的 md 清单。
func TestRewindSessionTruncatesAndBuildsDoc(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	sess := mustSession(t, s, "回退测试", "idle")

	// 被截断消息独占的附件：回退后实体与磁盘文件都应清理。
	attDir := filepath.Join(s.attachmentRoot(), strconv.Itoa(int(sess.ID)))
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	attPath := filepath.Join(attDir, "orphan.png")
	if err := os.WriteFile(attPath, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	orphan := &model.OpsAgentAttachment{
		SessionID: sess.ID, Kind: "tool", Name: "orphan.png", MimeType: "image/png",
		Size: 3, Width: 1, Height: 1, Path: attPath,
	}
	if err := s.db.Create(orphan).Error; err != nil {
		t.Fatal(err)
	}
	orphanRef := model.OpsAgentAttachmentRef{ID: orphan.ID, Name: orphan.Name, MimeType: orphan.MimeType}

	// 回退点之前消息引用的附件必须保留（prune 只清理没人引用的）。
	keepDir := filepath.Join(s.attachmentRoot(), strconv.Itoa(int(sess.ID)))
	keepPath := filepath.Join(keepDir, "keep.png")
	if err := os.WriteFile(keepPath, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	keepAtt := &model.OpsAgentAttachment{
		SessionID: sess.ID, Kind: "user", Name: "keep.png", MimeType: "image/png",
		Size: 4, Width: 1, Height: 1, Path: keepPath,
	}
	if err := s.db.Create(keepAtt).Error; err != nil {
		t.Fatal(err)
	}
	keepRef := model.OpsAgentAttachmentRef{ID: keepAtt.ID, Name: keepAtt.Name, MimeType: keepAtt.MimeType}

	// 消息的 Attachments 必须随 Create 一起写（GORM serializer 不支持 Update 单列赋值）。
	keep := &model.OpsAgentMessage{
		SessionID: sess.ID, Role: "user", Content: "改一下 nginx",
		Attachments: []model.OpsAgentAttachmentRef{keepRef},
	}
	if err := s.db.Create(keep).Error; err != nil {
		t.Fatal(err)
	}
	cutFrom := seedMessage(t, s, sess.ID, "assistant", "好的")
	toolRow := &model.OpsAgentMessage{
		SessionID: sess.ID, Role: "tool", Content: `{"ok":true}`,
		Attachments: []model.OpsAgentAttachmentRef{orphanRef},
	}
	if err := s.db.Create(toolRow).Error; err != nil {
		t.Fatal(err)
	}
	seedMessage(t, s, sess.ID, "assistant", "已改完")

	// 回退点及其之前的变更保留在库里（文件已改、消息也保留）；只导出回退点之后的。
	longContent := strings.Repeat("server_name example.com;\n", 600)
	s.db.Create(&model.OpsAgentFileChange{
		SessionID: sess.ID, ToolMessageID: keep.ID, Tool: "edit_file", Path: "/etc/nginx/a.conf",
		Arguments: `{"path":"/etc/nginx/a.conf","old_string":"x","new_string":"y"}`,
	})
	s.db.Create(&model.OpsAgentFileChange{
		SessionID: sess.ID, ToolMessageID: toolRow.ID, Tool: "write_file", Path: "/etc/nginx/b.conf",
		Arguments: `{"path":"/etc/nginx/b.conf","content":` + strconv.Quote(longContent) + `}`,
	})
	s.db.Create(&model.OpsAgentFileChange{
		SessionID: sess.ID, ToolMessageID: cutFrom.ID + 1000, Tool: "edit_file", Path: "/etc/nginx/c.conf",
		Arguments: `{"path":"/etc/nginx/c.conf","old_string":"1","new_string":"2"}`,
	})
	s.db.Create(&model.OpsAgentQueueItem{SessionID: sess.ID, Content: "排队中的下一步"})
	s.db.Model(sess).Update("todos", `[{"id":"1","content":"旧任务","status":"in_progress"}]`)

	res, err := s.RewindSession(sess.ID, keep.ID)
	if err != nil {
		t.Fatalf("回退失败: %v", err)
	}
	// keep 自身保留；cutFrom 及其后的 3 条被删；清单行新增 1 条。
	if res.Truncated != 3 {
		t.Fatalf("截断条数 = %d, 期望 3", res.Truncated)
	}
	// 回退点之后的 2 条变更进入清单（keep.ID 那条在回退点之前，不导出）。
	if len(res.Files) != 2 || res.Files[0].Path != "/etc/nginx/b.conf" || res.Files[1].Path != "/etc/nginx/c.conf" {
		t.Fatalf("文件清单异常: %+v", res.Files)
	}
	// 完整参数不能被 2000 字符截断：长 content 必须原样出现在清单里。
	if len(longContent) <= 2000 {
		t.Fatal("测试前提错误：内容应超过消息 ToolArgs 的截断阈值")
	}
	if !strings.Contains(res.Doc, "server_name example.com;") {
		t.Fatal("清单应包含完整 content")
	}
	if !strings.Contains(res.Doc, "# 会话回退清单") {
		t.Fatal("清单缺少标题")
	}
	if !strings.Contains(res.Doc, "edit_file") || !strings.Contains(res.Doc, "write_file") {
		t.Fatal("清单应列出两类操作")
	}

	// 回退点之后的消息与排队项应清空，清单行贴在回退点后。
	var rows []model.OpsAgentMessage
	s.db.Where("session_id = ?", sess.ID).Order("id asc").Find(&rows)
	if len(rows) != 2 || rows[0].ID != keep.ID || rows[1].Role != noteRole {
		t.Fatalf("回退后消息异常: %+v", rows)
	}
	var queueCount int64
	s.db.Model(&model.OpsAgentQueueItem{}).Where("session_id = ?", sess.ID).Count(&queueCount)
	if queueCount != 0 {
		t.Fatalf("排队消息应清空，剩 %d", queueCount)
	}
	var afterCount int64
	s.db.Model(&model.OpsAgentFileChange{}).Where("session_id = ? AND tool_message_id > ?", sess.ID, keep.ID).Count(&afterCount)
	if afterCount != 0 {
		t.Fatalf("回退点之后的变更记录应删除，剩 %d", afterCount)
	}
	var reloaded model.OpsAgentSession
	s.db.First(&reloaded, sess.ID)
	if reloaded.Status != "idle" || reloaded.Todos != "" {
		t.Fatalf("回退后会话状态异常: status=%s todos=%q", reloaded.Status, reloaded.Todos)
	}
	// 被截断消息独占的附件应连同磁盘文件一起清掉。
	var attLeft int64
	s.db.Model(&model.OpsAgentAttachment{}).Where("id = ?", orphan.ID).Count(&attLeft)
	if attLeft != 0 {
		t.Fatal("回退后孤立附件记录未清理")
	}
	if _, err := os.Stat(attPath); !os.IsNotExist(err) {
		t.Fatal("回退后孤立附件文件未删除")
	}
	var keptAtt model.OpsAgentAttachment
	if err := s.db.First(&keptAtt, keepAtt.ID).Error; err != nil {
		t.Fatal("回退点之前消息引用的附件被误删")
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatal("回退点之前消息引用的附件文件被误删")
	}

	// 再次回退：旧清单一并清掉，只保留最新一份。清单行不算「被截断的消息」。
	again, err := s.RewindSession(sess.ID, keep.ID)
	if err != nil {
		t.Fatalf("再次回退失败: %v", err)
	}
	if again.Truncated != 0 {
		t.Fatalf("二次回退截断条数 = %d, 期望 0（只剩旧清单行）", again.Truncated)
	}
	s.db.Where("session_id = ? AND role = ?", sess.ID, noteRole).Find(&rows)
	if len(rows) != 1 {
		t.Fatalf("清单行应只有 1 条，实际 %d", len(rows))
	}
}

// 回退到会话开头（messageId=0）：删除全部消息，清单贴在最前面，供「编辑首条消息」使用。
func TestRewindToSessionStart(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	sess := mustSession(t, s, "从头开始", "idle")
	seedMessage(t, s, sess.ID, "user", "第一条")
	second := seedMessage(t, s, sess.ID, "assistant", "第二条")
	s.db.Create(&model.OpsAgentFileChange{
		SessionID: sess.ID, ToolMessageID: second.ID, Tool: "write_file", Path: "/a.conf",
		Arguments: `{"path":"/a.conf","content":"x"}`,
	})

	res, err := s.RewindSession(sess.ID, 0)
	if err != nil {
		t.Fatalf("回退到开头失败: %v", err)
	}
	if res.Truncated != 2 {
		t.Fatalf("应截断 2 条，实际 %d", res.Truncated)
	}
	if len(res.Files) != 1 || res.Files[0].Path != "/a.conf" {
		t.Fatalf("清单应包含全部变更: %+v", res.Files)
	}
	if !strings.Contains(res.Doc, "回退点：会话开头") {
		t.Fatalf("清单应标明回退到会话开头: %s", res.Doc)
	}
	var rows []model.OpsAgentMessage
	s.db.Where("session_id = ?", sess.ID).Order("id asc").Find(&rows)
	if len(rows) != 1 || rows[0].Role != noteRole {
		t.Fatalf("回退到开头后应只剩清单行: %+v", rows)
	}
}

func TestRewindRejectsRunningAndMissingTarget(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	running := mustSession(t, s, "运行中", "running")
	msg := seedMessage(t, s, running.ID, "user", "hi")
	if _, err := s.RewindSession(running.ID, msg.ID); err == nil {
		t.Fatal("运行中的会话应拒绝回退")
	}
	idle := mustSession(t, s, "空闲", "idle")
	if _, err := s.RewindSession(idle.ID, 999999); err == nil {
		t.Fatal("不存在的目标消息应报错")
	}
	// 跨会话的目标消息不能被接受
	other := seedMessage(t, s, running.ID, "user", "x")
	if _, err := s.RewindSession(idle.ID, other.ID); err == nil {
		t.Fatal("其他会话的消息不能作为回退目标")
	}
}

// 分叉：消息（含工具轨迹）复制到新会话，附件实体独立复制，原会话不变。
func TestForkSessionCopiesHistory(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	sess := mustSession(t, s, "分叉源", "idle")

	// 附件：原图 + 缩略图落到源会话目录，消息引用它。
	srcDir := filepath.Join(s.attachmentRoot(), strconv.Itoa(int(sess.ID)))
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(srcDir, "1-a.png")
	thumbPath := filepath.Join(srcDir, "1-a-thumb.jpg")
	if err := os.WriteFile(srcPath, []byte("png-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(thumbPath, []byte("thumb-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	att := &model.OpsAgentAttachment{
		SessionID: sess.ID, Kind: "user", Name: "a.png", MimeType: "image/png",
		Size: 9, Width: 10, Height: 10, Path: srcPath, ThumbPath: thumbPath,
	}
	if err := s.db.Create(att).Error; err != nil {
		t.Fatal(err)
	}

	u := &model.OpsAgentMessage{SessionID: sess.ID, Role: "user", Content: "看图改配置",
		Attachments: []model.OpsAgentAttachmentRef{{ID: att.ID, Name: "a.png", MimeType: "image/png"}}}
	a := &model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant", Content: "改好了", Meta: `{"toolCalls":[]}`}
	tool := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", Content: `{"ok":true}`,
		ToolName: "edit_file", ToolArgs: `{"path":"/a"}`}
	for _, r := range []*model.OpsAgentMessage{u, a, tool} {
		if err := s.db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	late := seedMessage(t, s, sess.ID, "user", "这条在分叉点之后，不应复制")
	s.db.Create(&model.OpsAgentFileChange{
		SessionID: sess.ID, ToolMessageID: tool.ID, Tool: "edit_file",
		Path: "/a", Arguments: `{"path":"/a","old_string":"1","new_string":"2"}`,
	})

	forked, err := s.ForkSession(sess.ID, tool.ID, "分叉1")
	if err != nil {
		t.Fatalf("分叉失败: %v", err)
	}
	if forked.Title != "分叉1" || forked.Source != "fork" || forked.Status != "idle" {
		t.Fatalf("新会话字段异常: %+v", forked)
	}
	if forked.DefenseMode != sess.DefenseMode || (forked.HostID == nil) != (sess.HostID == nil) {
		t.Fatal("分叉应继承防御模式与绑定主机")
	}

	var copied []model.OpsAgentMessage
	s.db.Where("session_id = ?", forked.ID).Order("id asc").Find(&copied)
	if len(copied) != 3 {
		t.Fatalf("分叉应复制 3 条消息，实际 %d", len(copied))
	}
	if copied[0].Content != "看图改配置" || copied[2].ToolName != "edit_file" {
		t.Fatalf("消息内容复制异常: %+v", copied)
	}
	// 分叉点之后的消息不能带过去
	for _, m := range copied {
		if m.Content == late.Content {
			t.Fatal("分叉点之后的消息被错误复制")
		}
	}
	// 附件：新 ID、新文件、内容一致；原附件仍在。
	newRef := copied[0].Attachments
	if len(newRef) != 1 || newRef[0].ID == att.ID {
		t.Fatalf("附件应重新映射到新 ID: %+v", newRef)
	}
	var newAtt model.OpsAgentAttachment
	if err := s.db.First(&newAtt, newRef[0].ID).Error; err != nil {
		t.Fatalf("新附件记录缺失: %v", err)
	}
	if newAtt.SessionID != forked.ID || newAtt.Path == srcPath {
		t.Fatalf("附件应复制到新会话目录: %+v", newAtt)
	}
	got, err := os.ReadFile(newAtt.Path)
	if err != nil || string(got) != "png-bytes" {
		t.Fatalf("附件文件内容不一致: %v %q", err, got)
	}
	// 文件变更记录同样复制并重映射
	var changes []model.OpsAgentFileChange
	s.db.Where("session_id = ?", forked.ID).Find(&changes)
	if len(changes) != 1 || changes[0].ToolMessageID == 0 {
		t.Fatalf("文件变更记录未复制: %+v", changes)
	}
	// 原会话不受影响
	var srcRows int64
	s.db.Model(&model.OpsAgentMessage{}).Where("session_id = ?", sess.ID).Count(&srcRows)
	if srcRows != 4 {
		t.Fatalf("原会话消息数被改动: %d", srcRows)
	}
}

// 运行中允许分叉已定稿的切点：源会话仍在运行（内存 runners 仍在），
// 只复制切点之前的历史，原会话与切点之后的流式/执行中消息不受影响。
func TestForkSessionWhileRunningCopiesSettledPrefix(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir(), runs: map[uint]*sessionRun{}}
	sess := mustSession(t, s, "运行中分叉", "running")
	s.runs[sess.ID] = &sessionRun{cancel: func() {}}

	_ = seedMessage(t, s, sess.ID, "user", "第一问")
	_ = seedMessage(t, s, sess.ID, "assistant", "第一答")
	liveUser := seedMessage(t, s, sess.ID, "user", "正在跑的第二问")
	streaming := &model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant", Content: "半截回答", Meta: metaStreamingJSON()}
	if err := s.db.Create(streaming).Error; err != nil {
		t.Fatal(err)
	}
	pendingTool := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "host_exec",
		Meta: metaPhaseJSON("c1", "dispatching", true)}
	if err := s.db.Create(pendingTool).Error; err != nil {
		t.Fatal(err)
	}

	forked, err := s.ForkSession(sess.ID, liveUser.ID, "")
	if err != nil {
		t.Fatalf("运行中分叉已定稿切点失败: %v", err)
	}
	if forked.Status != "idle" || forked.Source != "fork" || !strings.HasPrefix(forked.Title, "分叉 · ") {
		t.Fatalf("新会话字段异常: %+v", forked)
	}
	var copied []model.OpsAgentMessage
	s.db.Where("session_id = ?", forked.ID).Order("id asc").Find(&copied)
	if len(copied) != 3 {
		t.Fatalf("分叉应只复制切点及之前的 3 条消息，实际 %d: %+v", len(copied), copied)
	}
	want := []string{"第一问", "第一答", "正在跑的第二问"}
	for i, w := range want {
		if copied[i].Content != w {
			t.Fatalf("第 %d 条复制内容 = %q, 期望 %q", i, copied[i].Content, w)
		}
	}
	// 源会话保持运行且消息未被改动。
	cur, err := s.GetSession(sess.ID)
	if err != nil || cur.Status != "running" || s.runs[sess.ID] == nil {
		t.Fatalf("源会话运行态被改动: %+v %v", cur, err)
	}
	var srcCount int64
	s.db.Model(&model.OpsAgentMessage{}).Where("session_id = ?", sess.ID).Count(&srcCount)
	if srcCount != 5 {
		t.Fatalf("源会话消息数被改动: %d", srcCount)
	}
}

// 切点集合含仍在流式生成/未定稿的工具行时必须拒绝：新会话没有 runner 能推进它们。
func TestForkSessionRejectsInFlightCutPoint(t *testing.T) {
	isInFlight := func(err error) bool {
		coded, ok := i18n.Coded(err)
		return ok && coded.Code == "opsagent.fork_in_flight"
	}
	s := &Service{db: testDB(t), dataDir: t.TempDir(), runs: map[uint]*sessionRun{}}
	sess := mustSession(t, s, "运行中", "running")
	_ = seedMessage(t, s, sess.ID, "user", "开始")
	streaming := &model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant", Content: "写一半", Meta: metaStreamingJSON()}
	if err := s.db.Create(streaming).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ForkSession(sess.ID, streaming.ID, ""); !isInFlight(err) {
		t.Fatalf("流式助手行本身作为切点应被拒绝: %v", err)
	}
	after := seedMessage(t, s, sess.ID, "user", "更晚的切点")
	if _, err := s.ForkSession(sess.ID, after.ID, ""); !isInFlight(err) {
		t.Fatalf("快照含流式助手行应被拒绝: %v", err)
	}

	// 未定稿工具行（declared/approval/dispatching 且没有活跃后台回执）同样拒绝。
	s2 := mustSession(t, s, "工具执行中", "running")
	_ = seedMessage(t, s, s2.ID, "user", "查状态")
	assistant := &model.OpsAgentMessage{SessionID: s2.ID, Role: "assistant",
		Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "host_exec", `{}`)})}
	if err := s.db.Create(assistant).Error; err != nil {
		t.Fatal(err)
	}
	tool := &model.OpsAgentMessage{SessionID: s2.ID, Role: "tool", ToolName: "host_exec", ToolBatchID: assistant.ID,
		Meta: metaPhaseJSON("c1", "dispatching", true)}
	if err := s.db.Create(tool).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ForkSession(s2.ID, tool.ID, ""); !isInFlight(err) {
		t.Fatalf("未定稿工具行作为切点应被拒绝: %v", err)
	}
}

// 活跃后台任务回执（pendingActive）在运行中分叉时允许复制，并由 forkRowMeta 冻结为静态回执。
func TestForkSessionWhileRunningFreezesActiveReceipt(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir(), runs: map[uint]*sessionRun{}}
	sess := mustSession(t, s, "后台运行中", "running")
	_ = seedMessage(t, s, sess.ID, "user", "起命令")
	assistant := &model.OpsAgentMessage{SessionID: sess.ID, Role: "assistant",
		Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "host_exec", `{}`)})}
	if err := s.db.Create(assistant).Error; err != nil {
		t.Fatal(err)
	}
	receipt := &model.OpsAgentMessage{SessionID: sess.ID, Role: "tool", ToolName: "host_exec", Content: "命令已转后台",
		ToolBatchID: assistant.ID, Meta: metaJobJSON("c1", JobView{ID: 3, Status: "running", Background: true}, true)}
	if err := s.db.Create(receipt).Error; err != nil {
		t.Fatal(err)
	}
	nextUser := seedMessage(t, s, sess.ID, "user", "继续")

	forked, err := s.ForkSession(sess.ID, nextUser.ID, "后台分叉")
	if err != nil {
		t.Fatalf("运行中带活跃回执的分叉应允许: %v", err)
	}
	var copied []model.OpsAgentMessage
	s.db.Where("session_id = ?", forked.ID).Order("id asc").Find(&copied)
	if len(copied) != 4 {
		t.Fatalf("分叉消息数 = %d, 期望 4", len(copied))
	}
	got := copied[2]
	if metaBool(got.Meta, "pending") || metaBool(got.Meta, "pendingActive") {
		t.Fatalf("分叉回执不应保留实时等待标记: %s", got.Meta)
	}
	if !metaBool(got.Meta, "forkReceipt") || !strings.Contains(got.Content, "命令已转后台") ||
		!strings.Contains(got.Content, strconv.Itoa(int(sess.ID))) {
		t.Fatalf("分叉回执未冻结为静态快照: meta=%s content=%q", got.Meta, got.Content)
	}
}

// 只记录真正写盘成功的变更：错误文本与 {"ok":false} 都不应记录。
func TestFileChangeSucceeded(t *testing.T) {
	cases := map[string]bool{
		`{"ok":true,"path":"/a","bytes":1}`: true,
		` {"ok":true} `:                     true,
		`{"ok":false}`:                      false,
		`错误: 权限不足`:                          false,
		`等待用户确认该操作…`:                        false,
		``:                                  false,
	}
	for text, want := range cases {
		if got := fileChangeSucceeded(text); got != want {
			t.Fatalf("fileChangeSucceeded(%q) = %v, 期望 %v", text, got, want)
		}
	}
}

// 回退清单超长时截断，并提示剩余条目去工具卡片查看。
func TestRewindDocTruncatesHugeChanges(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	sess := mustSession(t, s, "超长清单", "idle")
	keep := seedMessage(t, s, sess.ID, "user", "开始")
	// 多条超大写入：拼接后必然超过 maxRewindDocChars
	huge := strings.Repeat("A", 20_000)
	for i := 0; i < 10; i++ {
		row := seedMessage(t, s, sess.ID, "tool", `{"ok":true}`)
		s.db.Create(&model.OpsAgentFileChange{
			SessionID: sess.ID, ToolMessageID: row.ID, Tool: "write_file", Path: "/big.conf",
			Arguments: `{"path":"/big.conf","content":"` + huge + `"}`,
		})
	}
	res, err := s.RewindSession(sess.ID, keep.ID)
	if err != nil {
		t.Fatalf("回退失败: %v", err)
	}
	if len(res.Doc) > maxRewindDocChars+2000 {
		t.Fatalf("清单未截断，长度 %d", len(res.Doc))
	}
	if !strings.Contains(res.Doc, "清单过长已截断") {
		t.Fatal("截断时应给出提示")
	}
	if len(res.Files) != 10 {
		t.Fatalf("结构化视图仍应完整返回 10 条，实际 %d", len(res.Files))
	}
}
