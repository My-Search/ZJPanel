package opsagent

import (
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

// 普通文本文件：原样落盘、无缩略图，模型上下文按文本内联。
func TestSaveTextAttachmentAndInline(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db, dataDir: t.TempDir()}

	a, err := s.SaveAttachment(9, "user", "app.log", "text/plain", []byte("2026-01-01 boot ok\n"))
	if err != nil {
		t.Fatalf("保存文本附件失败: %v", err)
	}
	if a.ThumbPath != "" {
		t.Fatalf("普通文件不应生成缩略图: %+v", a)
	}
	if filepath.Ext(a.Path) != ".log" {
		t.Fatalf("应保留原扩展名，实际 %s", a.Path)
	}
	texts := s.attachmentTexts([]model.OpsAgentAttachmentRef{AttachmentRef(a)})
	for _, want := range []string{"<attached_file", `name="app.log"`, "2026-01-01 boot ok"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("文本附件未正确内联，缺少 %q：%s", want, texts)
		}
	}
}

// SVG 声明为 image/* 但不走图片压缩通道：按普通文件保存；SVG 是文本，可以内联给模型，
// 但不能作为多模态图片 base64 发送。
func TestSaveSVGAsFileNotMultimodal(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db, dataDir: t.TempDir()}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><text>icon</text></svg>`)
	a, err := s.SaveAttachment(0, "user", "icon.svg", "image/svg+xml", svg)
	if err != nil {
		t.Fatalf("保存 SVG 失败: %v", err)
	}
	if a.MimeType != "image/svg+xml" || a.ThumbPath != "" {
		t.Fatalf("SVG 应按普通文件保存: %+v", a)
	}
	if parts := s.attachmentParts([]model.OpsAgentAttachmentRef{AttachmentRef(a)}); len(parts) != 0 {
		t.Fatalf("SVG 不应作为多模态图片发送，实际 %d 个片段", len(parts))
	}
	if texts := s.attachmentTexts([]model.OpsAgentAttachmentRef{AttachmentRef(a)}); !strings.Contains(texts, "<svg") {
		t.Fatalf("SVG 文本应可内联: %s", texts)
	}
}

// 会话下载依赖全量导出：工具轨迹/回退清单/附件清单都要出现在 Markdown 里。
func TestExportMarkdownIncludesFullHistory(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}
	sess := model.OpsAgentSession{Title: "排查磁盘", Source: "manual", Status: "idle", DefenseMode: ModeObserve}
	if err := db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	rows := []model.OpsAgentMessage{
		{SessionID: sess.ID, Role: "user", Content: "看看 /var 为什么满了"},
		{SessionID: sess.ID, Role: "assistant", Content: "先查目录"},
		{SessionID: sess.ID, Role: "tool", ToolName: "host_exec", ToolArgs: `{"command":"du -sh /var/*"}`, Content: "1.2G /var/log"},
		{SessionID: sess.ID, Role: "note", Content: "```md\n回退清单\n```"},
		{SessionID: sess.ID, Role: "assistant", Content: "结论：日志占满"},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	md, err := s.ExportMarkdown(sess.ID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	for _, want := range []string{"# 排查磁盘", "## 用户", "## 助手", "host_exec", "du -sh /var/*", "回退清单", "结论：日志占满"} {
		if !strings.Contains(md, want) {
			t.Fatalf("导出缺少 %q：\n%s", want, md)
		}
	}
}
