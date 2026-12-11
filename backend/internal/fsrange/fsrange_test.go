package fsrange

import (
	"bytes"
	"testing"
)

func windowText(t *testing.T, content string, req Request, maxBytes int) (string, int64) {
	t.Helper()
	r := bytes.NewReader([]byte(content))
	size := int64(len(content))
	start, err := Resolve(r, size, req)
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	data, err := Read(r, size, start, maxBytes)
	if err != nil {
		t.Fatalf("Read 失败: %v", err)
	}
	return string(data), start
}

func TestResolveTailLines(t *testing.T) {
	cases := []struct {
		content string
		lines   int
		want    string
	}{
		{"a\nb\nc\nd\ne\n", 2, "d\ne\n"},
		{"a\nb\nc\nd\ne", 2, "d\ne"},
		{"a\nb\nc", 1, "c"},
		{"a\nb\nc", 10, "a\nb\nc"},
		{"中\n文\n", 1, "文\n"},
	}
	for _, c := range cases {
		got, _ := windowText(t, c.content, Request{TailLines: c.lines}, 0)
		if got != c.want {
			t.Fatalf("tail %d of %q = %q, want %q", c.lines, c.content, got, c.want)
		}
	}
}

func TestResolveLineOffset(t *testing.T) {
	cases := []struct {
		content string
		line    int
		want    string
	}{
		{"a\nb\nc\n", 1, "a\nb\nc\n"},
		{"a\nb\nc\n", 2, "b\nc\n"},
		{"a\nb\nc\n", 3, "c\n"},
		{"a\nb\nc\n", 9, ""},
		{"中\n文\n", 2, "文\n"},
	}
	for _, c := range cases {
		got, _ := windowText(t, c.content, Request{LineOffset: c.line}, 0)
		if got != c.want {
			t.Fatalf("line %d of %q = %q, want %q", c.line, c.content, got, c.want)
		}
	}
}

func TestReadStopsAtMaxBytes(t *testing.T) {
	content := "0123456789abcdef"
	got, start := windowText(t, content, Request{}, 4)
	if got != "0123" || start != 0 {
		t.Fatalf("窗口读取异常: got=%q start=%d", got, start)
	}
	// 起点超过文件尾：空内容，不报错。
	got, _ = windowText(t, content, Request{StartByte: 100}, 4)
	if got != "" {
		t.Fatalf("超出文件尾应返回空: %q", got)
	}
	// 窗口字节自动收敛到文件尾。
	got, _ = windowText(t, content, Request{StartByte: 14}, 64<<10)
	if got != "ef" {
		t.Fatalf("末尾窗口异常: %q", got)
	}
}

// 尾行数超过窗口字节数时：窗口必须贴着文件尾，且起点落在行首。
func TestResolveTailClampsToWindowAndAligns(t *testing.T) {
	var b bytes.Buffer
	for i := 0; i < 200; i++ {
		b.WriteString("xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")
		b.WriteByte('\n')
	}
	content := b.String()
	r := bytes.NewReader([]byte(content))
	start, err := Resolve(r, int64(len(content)), Request{TailLines: 200, MaxBytes: 1024})
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if int64(len(content))-start > 1024 {
		t.Fatalf("尾部窗口没有贴着文件尾: start=%d size=%d", start, len(content))
	}
	if start > 0 && content[start-1] != '\n' {
		t.Fatalf("尾部窗口起点不在行首: start=%d byte=%q", start, content[start-1])
	}
	data, err := Read(r, int64(len(content)), start, 0)
	if err != nil {
		t.Fatalf("Read 失败: %v", err)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("尾部窗口未读完到最后一行行尾: %q", data)
	}
}

func TestNormalizeMaxBytes(t *testing.T) {
	if NormalizeMaxBytes(0) != DefaultMaxBytes {
		t.Fatalf("缺省窗口应为 %d", DefaultMaxBytes)
	}
	if NormalizeMaxBytes(10<<20) != MaxMaxBytes {
		t.Fatalf("窗口应被压到 %d", MaxMaxBytes)
	}
	if NormalizeMaxBytes(100) != 100 {
		t.Fatal("合法窗口不应被改写")
	}
}
