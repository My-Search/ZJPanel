package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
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
