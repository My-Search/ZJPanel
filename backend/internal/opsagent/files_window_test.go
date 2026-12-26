package opsagent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"zjpanel/backend/internal/fsrange"
)

// makeLogFile 生成 n 行、每行唯一可定位的日志文件，返回路径与逐行内容。
func makeLogFile(t *testing.T, n int, payload string) (string, []string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "app.log")
	lines := make([]string, n)
	var b strings.Builder
	for i := 0; i < n; i++ {
		lines[i] = fmt.Sprintf("line-%05d %s", i, payload)
		b.WriteString(lines[i])
		b.WriteByte('\n')
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p, lines
}

func lineIndex(lines []string, want string) int {
	for i, l := range lines {
		if l == want {
			return i
		}
	}
	return -1
}

func decodeRead(t *testing.T, text string) readTextOutput {
	t.Helper()
	if !json.Valid([]byte(text)) {
		t.Fatalf("read_file 返回的 JSON 不合法（正是旧实现被 8000 字截断的问题）:\n%s", text)
	}
	var out readTextOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("解析 read_file 结果失败: %v\n%s", err, text)
	}
	return out
}

// 大型文本文件：一次只给一个窗口，JSON 必须完整可解析，且预算内收缩行数。
func TestToolReadFileWindowPagination(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p, lines := makeLogFile(t, 3000, strings.Repeat("x", 60))

	res, err := s.ToolReadFile(map[string]any{"path": p})
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	text := res.Content[0].Text
	if got := utf8.RuneCountInString(text); got > readTextBudgetChars {
		t.Fatalf("单次结果超预算: %d > %d", got, readTextBudgetChars)
	}
	out := decodeRead(t, text)
	if !out.OK || out.FileBytes <= 64<<10 {
		t.Fatalf("结果元信息异常: %+v", out)
	}
	if !out.Truncated || out.NextOffsetBytes <= 0 || out.NextOffsetBytes != out.EndByte {
		t.Fatalf("分页游标异常: %+v", out)
	}
	if out.Range == nil || out.Range.Start != 1 {
		t.Fatalf("从文件头读时应给出行号: %+v", out.Range)
	}
	gotLines := strings.Split(out.Content, "\n")
	if len(gotLines) < 2 {
		t.Fatalf("内容过少: %q", out.Content)
	}
	if idx := lineIndex(lines, gotLines[0]); idx != 0 {
		t.Fatalf("首行不是第 1 行: idx=%d", idx)
	}
	lastIdx := lineIndex(lines, gotLines[len(gotLines)-1])
	if lastIdx < 0 {
		t.Fatalf("末行不完整/被切断: %q", gotLines[len(gotLines)-1])
	}

	// 续读必须紧接上一段，不重不漏。
	res2, err := s.ToolReadFile(map[string]any{"path": p, "offsetBytes": out.NextOffsetBytes})
	if err != nil {
		t.Fatalf("续读失败: %v", err)
	}
	out2 := decodeRead(t, res2.Content[0].Text)
	if out2.StartByte != out.NextOffsetBytes {
		t.Fatalf("续读起点未生效: %d != %d", out2.StartByte, out.NextOffsetBytes)
	}
	next := strings.Split(out2.Content, "\n")[0]
	if idx := lineIndex(lines, next); idx != lastIdx+1 {
		t.Fatalf("续读错位: 期望第 %d 行，实际 %q", lastIdx+1, next)
	}
}

// 读源码片段：offset+limit 一次取行区间，lineNumbers=true 直接带「行号<TAB>」。
func TestToolReadFileLineNumbers(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p, lines := makeLogFile(t, 30, "src")
	res, err := s.ToolReadFile(map[string]any{"path": p, "offset": 10, "limit": 3, "lineNumbers": true})
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	out := decodeRead(t, res.Content[0].Text)
	want := fmt.Sprintf("10\t%s\n11\t%s\n12\t%s", lines[9], lines[10], lines[11])
	if out.Content != want {
		t.Fatalf("带行号内容不符:\n got=%q\nwant=%q", out.Content, want)
	}
	if out.Range == nil || out.Range.Start != 10 || out.Range.End != 12 {
		t.Fatalf("range 不符: %+v", out.Range)
	}
	if !strings.Contains(out.Note, "行号") {
		t.Fatalf("应提示已带行号: %q", out.Note)
	}
	// tailLines 无法确定起始行号时不能编造行号，给出说明即可。
	res, err = s.ToolReadFile(map[string]any{"path": p, "tailLines": 2, "lineNumbers": true})
	if err != nil {
		t.Fatal(err)
	}
	out = decodeRead(t, res.Content[0].Text)
	if strings.Contains(out.Content, "\t") || !strings.Contains(out.Note, "无法确定起始行号") {
		t.Fatalf("tail 不应编造行号: content=%q note=%q", out.Content, out.Note)
	}
}

// 看日志末尾：tailLines 直接给最后 N 行，且不再声称"后面还有内容"。
func TestToolReadFileTailLines(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p, lines := makeLogFile(t, 800, "tail-payload")

	res, err := s.ToolReadFile(map[string]any{"path": p, "tailLines": 10})
	if err != nil {
		t.Fatalf("tail 读取失败: %v", err)
	}
	out := decodeRead(t, res.Content[0].Text)
	got := strings.Split(out.Content, "\n")
	if len(got) != 10 || got[len(got)-1] != lines[len(lines)-1] {
		t.Fatalf("tail 内容异常: len=%d last=%q", len(got), got[len(got)-1])
	}
	if out.Truncated || out.NextOffsetBytes != 0 {
		t.Fatalf("读到文件尾不应再给续读游标: %+v", out)
	}
	if !out.HasEarlier || out.StartByte <= 0 {
		t.Fatalf("tail 应标记前面还有内容: %+v", out)
	}
	if out.Range != nil {
		t.Fatalf("tail 起点行号未知时不应编造行号: %+v", out.Range)
	}
}

// 窗口读取不能把整个大文件搬进内存/网络：只取 maxBytes。
func TestReadLocalWindowDoesNotReadWholeFile(t *testing.T) {
	p, _ := makeLogFile(t, 20000, strings.Repeat("y", 60))
	win, err := readLocalWindow(p, fsrange.Request{MaxBytes: 64 << 10})
	if err != nil {
		t.Fatalf("窗口读取失败: %v", err)
	}
	if win.Size <= 1<<20 {
		t.Fatalf("测试文件不够大: %d", win.Size)
	}
	if len(win.Data) > 64<<10 {
		t.Fatalf("窗口读取超出了 maxBytes: %d", len(win.Data))
	}
	if win.Start != 0 {
		t.Fatalf("缺省起点应为 0: %d", win.Start)
	}
}

// 单行超长（压缩过的 JSON/JS）：不能返回空内容，否则模型永远读不到东西。
func TestToolReadFileLongSingleLineProgresses(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p := filepath.Join(t.TempDir(), "minified.js")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", 300000)), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := s.ToolReadFile(map[string]any{"path": p})
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	first := decodeRead(t, res.Content[0].Text)
	if first.Content == "" || first.EndByte <= 0 {
		t.Fatalf("单行超长时没有给出任何内容: %+v", first)
	}
	if !first.Truncated || first.NextOffsetBytes != first.EndByte {
		t.Fatalf("单行超长时应能行内分页: %+v", first)
	}
	res2, err := s.ToolReadFile(map[string]any{"path": p, "offsetBytes": first.NextOffsetBytes})
	if err != nil {
		t.Fatalf("续读失败: %v", err)
	}
	second := decodeRead(t, res2.Content[0].Text)
	if second.StartByte != first.EndByte || second.EndByte <= first.EndByte {
		t.Fatalf("行内续读没有前进: first=%+v second=%+v", first, second)
	}
}

// tail 超预算时必须保住最新的行（日志看末尾的意义就在这里），不能给最早的那几行。
func TestToolReadFileTailKeepsNewestLines(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p, lines := makeLogFile(t, 1000, strings.Repeat("z", 480))

	res, err := s.ToolReadFile(map[string]any{"path": p, "tailLines": 200})
	if err != nil {
		t.Fatalf("tail 读取失败: %v", err)
	}
	text := res.Content[0].Text
	if got := utf8.RuneCountInString(text); got > readTextBudgetChars {
		t.Fatalf("tail 结果超预算: %d > %d", got, readTextBudgetChars)
	}
	out := decodeRead(t, text)
	got := strings.Split(out.Content, "\n")
	if got[len(got)-1] != lines[len(lines)-1] {
		t.Fatalf("tail 没有给到最后一行: %q", got[len(got)-1])
	}
	if out.Truncated {
		t.Fatalf("tail 读到文件尾不应再报 truncated: %+v", out)
	}
	if first := lineIndex(lines, got[0]); first < 800 {
		t.Fatalf("tail 预算收缩时丢了最新行（首行 index=%d）", first)
	}
}

// 中文每字 3 字节：预算按 rune 计，内容必须始终是合法 JSON 且不超预算。
func TestToolReadFileBudgetHoldsForCJK(t *testing.T) {
	s := &Service{db: testDB(t), dataDir: t.TempDir()}
	p, _ := makeLogFile(t, 1500, strings.Repeat("中文日志", 8))

	res, err := s.ToolReadFile(map[string]any{"path": p})
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	text := res.Content[0].Text
	if got := utf8.RuneCountInString(text); got > readTextBudgetChars {
		t.Fatalf("中文结果超预算: %d > %d", got, readTextBudgetChars)
	}
	out := decodeRead(t, text)
	if out.Content == "" || !out.Truncated {
		t.Fatalf("中文内容异常: %+v", out)
	}
}
