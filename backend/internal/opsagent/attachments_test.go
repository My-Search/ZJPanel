package opsagent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

// makeNoisePNG 生成高熵 PNG，用于验证「大图必压缩」。
func makeNoisePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(42))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(r.Intn(256))
		img.Pix[i+1] = uint8(r.Intn(256))
		img.Pix[i+2] = uint8(r.Intn(256))
		img.Pix[i+3] = 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("生成测试 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

func TestPrepareImageCompressesBigPNG(t *testing.T) {
	raw := makeNoisePNG(t, 2400, 1600)
	if len(raw) <= MaxImageBytes {
		t.Fatalf("测试图应大于预算，实际 %d", len(raw))
	}
	prep, err := PrepareImage(raw, "image/png")
	if err != nil {
		t.Fatalf("压缩失败: %v", err)
	}
	if prep.TransformedSize > MaxImageBytes {
		t.Fatalf("压缩后体积 %d 超过上限 %d", prep.TransformedSize, MaxImageBytes)
	}
	if longestEdge(prep.Width, prep.Height) > MaxImageDimension {
		t.Fatalf("压缩后长边 %d 超过上限 %d", longestEdge(prep.Width, prep.Height), MaxImageDimension)
	}
	if prep.Strategy == "original" || !prep.Resized {
		t.Fatalf("大图应被缩放/重编码，strategy=%s resized=%v", prep.Strategy, prep.Resized)
	}
	if _, _, err := image.Decode(bytes.NewReader(prep.Data)); err != nil {
		t.Fatalf("压缩结果不可解码: %v", err)
	}
}

func TestPrepareImageKeepsSmallPNG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 20, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 20; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	raw := buf.Bytes()
	prep, err := PrepareImage(raw, "image/png")
	if err != nil {
		t.Fatalf("小图处理失败: %v", err)
	}
	if prep.Strategy != "original" || !bytes.Equal(prep.Data, raw) {
		t.Fatalf("小图应原样透传，strategy=%s", prep.Strategy)
	}
}

func TestAttachmentStoreAndAdopt(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db, dataDir: t.TempDir()}
	sess := model.OpsAgentSession{Title: "附件", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	if err := db.Create(&sess).Error; err != nil {
		t.Fatal(err)
	}
	raw := makeNoisePNG(t, 300, 200)
	a, err := s.SaveImageAttachment(0, "user", "屏幕截图.png", "image/png", raw)
	if err != nil {
		t.Fatalf("保存附件失败: %v", err)
	}
	if _, err := os.Stat(a.Path); err != nil {
		t.Fatalf("附件文件不存在: %v", err)
	}
	if a.ThumbPath == "" {
		t.Fatal("应生成缩略图")
	}
	list, err := s.ValidateAttachments(sess.ID, []uint{a.ID})
	if err != nil || len(list) != 1 {
		t.Fatalf("认领附件失败: %v list=%d", err, len(list))
	}
	if list[0].SessionID != sess.ID {
		t.Fatalf("附件未认领到会话: %d", list[0].SessionID)
	}
	refs := attachmentRefs(list)
	if refs[0].MimeType == "" || refs[0].Width <= 0 || refs[0].Height <= 0 {
		t.Fatalf("附件元数据不完整: %+v", refs[0])
	}
}

func TestToolReadFileTextAndImage(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db, dataDir: t.TempDir()}
	dir := t.TempDir()
	textPath := filepath.Join(dir, "nginx.conf")
	content := "server {\n  listen 80;\n}\n"
	if err := os.WriteFile(textPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := s.ToolReadFile(map[string]any{"path": textPath, "offset": 2, "limit": 2})
	if err != nil {
		t.Fatalf("读文本失败: %v", err)
	}
	got := res.Content[0].Text
	var readOut readTextOutput
	if err := json.Unmarshal([]byte(got), &readOut); err != nil {
		t.Fatalf("read_file 应返回结构化 JSON: %v\n%s", err, got)
	}
	if readOut.Range.Start != 2 || readOut.Range.End != 3 || readOut.Range.Total == nil || *readOut.Range.Total != 3 {
		t.Fatalf("read_file 范围异常: %+v", readOut)
	}
	if readOut.Truncated || !bytes.Contains([]byte(readOut.Content), []byte("listen 80")) {
		t.Fatalf("read_file 内容异常: %+v", readOut)
	}

	imgPath := filepath.Join(dir, "shot.png")
	raw := makeNoisePNG(t, 1400, 900)
	if err := os.WriteFile(imgPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = s.ToolReadFile(map[string]any{"path": imgPath})
	if err != nil {
		t.Fatalf("读图片失败: %v", err)
	}
	if len(res.Content) != 2 || res.Content[1].Type != "image" {
		t.Fatalf("图片应返回 text+image 两个内容块: %+v", res.Content)
	}
	data, err := base64.StdEncoding.DecodeString(res.Content[1].Data)
	if err != nil || len(data) == 0 || len(data) > MaxImageBytes {
		t.Fatalf("图片 base64 异常: err=%v len=%d", err, len(data))
	}
}

func TestToolReadImageURL(t *testing.T) {
	raw := makeNoisePNG(t, 600, 400)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	s := &Service{dataDir: t.TempDir()}
	res, err := s.ToolReadFile(map[string]any{"url": srv.URL + "/shot.png"})
	if err != nil {
		t.Fatalf("读 URL 图片失败: %v", err)
	}
	if len(res.Content) != 2 || res.Content[1].Type != "image" {
		t.Fatalf("URL 图片应返回图片内容块: %+v", res.Content)
	}
}

func TestToolWriteFileLocal(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db, dataDir: t.TempDir()}
	p := filepath.Join(t.TempDir(), "sub", "a.conf")
	res, err := s.ToolWriteFile(map[string]any{"path": p, "content": "hello\n"})
	if err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	var writeOut writeFileOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &writeOut); err != nil {
		t.Fatalf("write_file 应返回结构化 JSON: %v", err)
	}
	if !writeOut.OK || writeOut.Bytes != 6 || writeOut.Append {
		t.Fatalf("write_file 结果异常: %+v", writeOut)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "hello\n" {
		t.Fatalf("写入结果异常: %v %q", err, got)
	}
	if _, err := s.ToolWriteFile(map[string]any{"path": p, "content": "world\n", "append": true}); err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	got, _ = os.ReadFile(p)
	if string(got) != "hello\nworld\n" {
		t.Fatalf("追加结果异常: %q", got)
	}
}

func TestToolEditFileLocal(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db, dataDir: t.TempDir()}
	p := filepath.Join(t.TempDir(), "nginx.conf")
	if err := os.WriteFile(p, []byte("server {\n  listen 80;\n  server_name a.com;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := s.ToolEditFile(map[string]any{
		"path":       p,
		"old_string": "listen 80;",
		"new_string": "listen 8080;",
	})
	if err != nil {
		t.Fatalf("编辑文件失败: %v", err)
	}
	var out editFileOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("edit_file 应返回结构化 JSON: %v", err)
	}
	if !out.OK || out.Replacements != 1 {
		t.Fatalf("edit_file 结果异常: %+v", out)
	}
	got, _ := os.ReadFile(p)
	if !bytes.Contains(got, []byte("listen 8080;")) || bytes.Contains(got, []byte("listen 80;")) {
		t.Fatalf("编辑后内容异常: %q", got)
	}

	// 多处匹配默认拒绝，避免误改。
	if _, err := s.ToolEditFile(map[string]any{
		"path": p, "old_string": "server", "new_string": "server",
	}); err == nil {
		t.Fatal("多处匹配且未开启 replace_all 时应报错")
	}
	if _, err := s.ToolEditFile(map[string]any{
		"path": p, "old_string": "server", "new_string": "server", "replace_all": true,
	}); err != nil {
		t.Fatalf("replace_all 应成功: %v", err)
	}
	if _, err := s.ToolEditFile(map[string]any{
		"path": p, "old_string": "不存在的片段", "new_string": "x",
	}); err == nil {
		t.Fatal("old_string 不存在时应报错")
	}

	// read_file 展示时会归一 CRLF；edit_file 应能按 LF 片段匹配 CRLF 文件并保留原换行风格。
	crlfPath := filepath.Join(t.TempDir(), "crlf.conf")
	if err := os.WriteFile(crlfPath, []byte("a\r\nb\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ToolEditFile(map[string]any{
		"path": crlfPath, "old_string": "a\nb", "new_string": "x\ny",
	}); err != nil {
		t.Fatalf("CRLF 文件编辑失败: %v", err)
	}
	got, _ = os.ReadFile(crlfPath)
	if string(got) != "x\r\ny\r\n" {
		t.Fatalf("CRLF 编辑后内容异常: %q", got)
	}
}

func TestQueueItemKeepsAttachments(t *testing.T) {
	db := testDB(t)
	s := &Service{db: db}
	sess := model.OpsAgentSession{Title: "q", Status: "idle", Source: "manual", DefenseMode: ModeObserve}
	_ = db.Create(&sess).Error
	refs := []model.OpsAgentAttachmentRef{{ID: 9, Name: "a.png", MimeType: "image/png", Size: 100, Width: 10, Height: 10}}
	if err := db.Create(&model.OpsAgentQueueItem{SessionID: sess.ID, Content: "看图", Attachments: refs}).Error; err != nil {
		t.Fatalf("排队写入失败: %v", err)
	}
	item, ok, err := s.takeQueueItem(sess.ID)
	if err != nil {
		t.Fatalf("出队失败: %v", err)
	}
	if !ok || len(item.Attachments) != 1 || item.Attachments[0].ID != 9 {
		t.Fatalf("排队附件丢失: %+v", item)
	}
	raw, _ := json.Marshal(item)
	if !bytes.Contains(raw, []byte(`"attachments":[`)) {
		t.Fatalf("排队项 JSON 应包含 attachments 数组: %s", raw)
	}
}

func TestOversizeAttachmentRejected(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	_, err := s.SaveImageAttachment(0, "user", "big.png", "image/png", make([]byte, MaxImageInputBytes+1))
	if err == nil {
		t.Fatal("超大图片应被拒绝")
	}
	_ = fmt.Sprintf("%v", err)
}

// write_file / edit_file 必须返回行数、sha256 与首尾行摘要，调用方无需再 cat/tail/wc 核对。
func TestFileToolResponsesIncludeDigest(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p := filepath.Join(t.TempDir(), "a.conf")
	res, err := s.ToolWriteFile(map[string]any{"path": p, "content": "first line\nlast line\n"})
	if err != nil {
		t.Fatal(err)
	}
	var writeOut writeFileOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &writeOut); err != nil {
		t.Fatal(err)
	}
	if writeOut.Lines != 2 || writeOut.FirstLine != "first line" || writeOut.LastLine != "last line" || len(writeOut.SHA256) != 64 {
		t.Fatalf("write_file 摘要字段异常: %+v", writeOut)
	}
	res, err = s.ToolEditFile(map[string]any{"path": p, "old_string": "last line", "new_string": "tail line"})
	if err != nil {
		t.Fatal(err)
	}
	var editOut editFileOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &editOut); err != nil {
		t.Fatal(err)
	}
	if editOut.Lines != 2 || editOut.LastLine != "tail line" || len(editOut.SHA256) != 64 || editOut.SHA256 == writeOut.SHA256 {
		t.Fatalf("edit_file 摘要字段异常: %+v", editOut)
	}
}

// edit_file 失配/多处匹配要给出可操作定位：最近片段、行号、首个差异；多处给起始行。
func TestEditFileDiagnostics(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p := filepath.Join(t.TempDir(), "main.go")
	content := "package main\n\nfunc main() {\n    println(\"hello\")\n}\n\nfunc again() {\n    return\n}\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := s.ToolEditFile(map[string]any{
		"path": p, "old_string": "func main() {\n\tprintln(\"hello\")", "new_string": "x",
	})
	if err == nil {
		t.Fatal("失配应报错")
	}
	msg := err.Error()
	for _, want := range []string{"最接近的匹配位于第 3-4 行", "首个差异位置：第 4 行", "缩进或空白不一致", "    4 |     println"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("失配诊断缺少 %q:\n%s", want, msg)
		}
	}
	_, err = s.ToolEditFile(map[string]any{
		"path": p, "old_string": "func ", "new_string": "fn ",
	})
	if err == nil {
		t.Fatal("多处匹配应报错")
	}
	if msg := err.Error(); !strings.Contains(msg, "匹配到 2 处") || !strings.Contains(msg, "起始行：3、7") {
		t.Fatalf("多处匹配诊断缺少起始行号: %s", msg)
	}
}
