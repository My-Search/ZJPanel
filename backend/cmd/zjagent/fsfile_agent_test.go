package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFsReadAndWriteCmd(t *testing.T) {
	dir := t.TempDir()
	c := &client{}
	p := filepath.Join(dir, "a.conf")

	ok, out := c.fsWriteCmd(map[string]any{
		"path":    p,
		"content": base64.StdEncoding.EncodeToString([]byte("hello\n")),
	})
	if !ok {
		t.Fatalf("fs_write 失败: %s", out)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "hello\n" {
		t.Fatalf("写入结果异常: %v %q", err, got)
	}

	ok, out = c.fsWriteCmd(map[string]any{
		"path":    p,
		"content": base64.StdEncoding.EncodeToString([]byte("world\n")),
		"append":  true,
	})
	if !ok {
		t.Fatalf("fs_write 追加失败: %s", out)
	}
	got, _ = os.ReadFile(p)
	if string(got) != "hello\nworld\n" {
		t.Fatalf("追加结果异常: %q", got)
	}

	ok, out = c.fsReadCmd(map[string]any{"path": p})
	if !ok {
		t.Fatalf("fs_read 失败: %s", out)
	}
	var res struct {
		Size    int64  `json:"size"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("fs_read 结果不是 JSON: %v", err)
	}
	data, err := base64.StdEncoding.DecodeString(res.Content)
	if err != nil || string(data) != "hello\nworld\n" || res.Size != 12 {
		t.Fatalf("fs_read 结果异常: size=%d data=%q err=%v", res.Size, data, err)
	}
}

func TestFsReadCmdDirectory(t *testing.T) {
	c := &client{}
	ok, out := c.fsReadCmd(map[string]any{"path": t.TempDir()})
	if !ok {
		t.Fatalf("目录 fs_read 应成功返回标记: %s", out)
	}
	var res struct {
		IsDir bool `json:"isDir"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || !res.IsDir {
		t.Fatalf("目录应返回 isDir=true: %v %s", err, out)
	}
}

// 窗口模式：stat 不传内容、tail 只回最后 N 行、offsetBytes 只回一段。
func TestFsReadWindowAndStat(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "app.log")
	lines := make([]string, 1200)
	var b strings.Builder
	for i := range lines {
		lines[i] = fmt.Sprintf("row-%04d", i)
		b.WriteString(lines[i])
		b.WriteByte('\n')
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &client{}

	ok, out := c.fsReadCmd(map[string]any{"path": p, "mode": "stat"})
	if !ok {
		t.Fatalf("stat 失败: %s", out)
	}
	var stat struct {
		Size    int64  `json:"size"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(out), &stat); err != nil {
		t.Fatalf("stat 结果不是 JSON: %v", err)
	}
	if stat.Size != int64(b.Len()) || stat.Content != "" {
		t.Fatalf("stat 应只给大小不给内容: size=%d content=%q", stat.Size, stat.Content)
	}

	ok, out = c.fsReadCmd(map[string]any{"path": p, "mode": "window", "tailLines": 5, "maxBytes": 64 << 10})
	if !ok {
		t.Fatalf("窗口 tail 读取失败: %s", out)
	}
	var win struct {
		Size    int64  `json:"size"`
		Offset  int64  `json:"offset"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(out), &win); err != nil {
		t.Fatalf("窗口结果不是 JSON: %v", err)
	}
	data, err := base64.StdEncoding.DecodeString(win.Content)
	if err != nil {
		t.Fatalf("窗口内容不是 base64: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(got) != 5 || got[4] != lines[len(lines)-1] {
		t.Fatalf("tail 内容异常: len=%d last=%q", len(got), got[len(got)-1])
	}
	if win.Offset <= 0 || win.Size != int64(b.Len()) {
		t.Fatalf("tail 元信息异常: %+v", win)
	}

	ok, out = c.fsReadCmd(map[string]any{"path": p, "mode": "window", "offsetBytes": 0, "maxBytes": 100})
	if !ok {
		t.Fatalf("窗口 offset 读取失败: %s", out)
	}
	if err := json.Unmarshal([]byte(out), &win); err != nil {
		t.Fatalf("窗口结果不是 JSON: %v", err)
	}
	data, _ = base64.StdEncoding.DecodeString(win.Content)
	if len(data) != 100 {
		t.Fatalf("窗口应按 maxBytes 截断: %d", len(data))
	}
}
