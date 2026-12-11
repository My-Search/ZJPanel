package opsagent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// read_file 传目录必须返回条目清单：Windows/macOS 没有 ls/glob，
// 模型只能靠它逐级确认路径，不能再报「目标是一个目录」。
func TestToolReadFileListsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "installer.log"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "Installer2"), 0o755); err != nil {
		t.Fatal(err)
	}

	s := &Service{}
	res, err := s.ToolReadFile(map[string]any{"path": dir})
	if err != nil {
		t.Fatalf("读目录不应报错: %v", err)
	}
	var out readDirOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("目录结果不是结构化 JSON: %v (%s)", err, res.Content[0].Text)
	}
	if !out.OK || !out.IsDir || out.Total != 2 || len(out.Entries) != 2 {
		t.Fatalf("目录条目异常: %+v", out)
	}
	// 目录排在文件前，且路径完整可用（模型据此再次 read_file）。
	if !out.Entries[0].IsDir || out.Entries[0].Name != "Installer2" {
		t.Fatalf("目录应排在前面: %+v", out.Entries)
	}
	if out.Entries[0].Path != filepath.Join(dir, "Installer2") {
		t.Fatalf("条目应带完整路径: %+v", out.Entries[0])
	}
}

// 路径不存在时，错误必须给出最近存在的目录与同级条目，模型才能自我纠正。
func TestToolReadFileMissingPathGivesHint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "installer.log"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "Installer2", "installer.log")

	s := &Service{}
	_, err := s.ToolReadFile(map[string]any{"path": missing})
	if err == nil {
		t.Fatal("不存在的路径应报错")
	}
	msg := err.Error()
	for _, want := range []string{"不存在", dir, "installer.log", "相近名称"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误信息缺少 %q: %s", want, msg)
		}
	}
	// 最深的已存在目录是 dir，缺失部分应被准确指出。
	if !strings.Contains(msg, "Installer2") {
		t.Fatalf("应指出缺失的部分: %s", msg)
	}
}

// 条目很多时宁可少给几条，也要保证返回的是完整 JSON（工具结果有 8000 字截断）。
func TestReadDirResultTrimsToValidJSON(t *testing.T) {
	dir := t.TempDir()
	longName := strings.Repeat("很长的日志文件名", 6)
	for i := 0; i < 200; i++ {
		p := filepath.Join(dir, fmt.Sprintf("%s-%02d.log", longName, i))
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s := &Service{}
	res := s.readDirResult(0, dir)
	if res.IsError {
		t.Fatalf("读目录失败: %s", res.Content[0].Text)
	}
	text := res.Content[0].Text
	if len(text) > dirListMaxBytes {
		t.Fatalf("目录清单超过上限: %d 字节", len(text))
	}
	var out readDirOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("截断后 JSON 非法: %v", err)
	}
	if out.Total != 200 || !out.Truncated || len(out.Entries) >= 200 {
		t.Fatalf("截断信息不正确: total=%d truncated=%v entries=%d", out.Total, out.Truncated, len(out.Entries))
	}
}

// 通道类失败不该再白白列一次目录（离线/无凭据时能省掉一次超时等待）。
func TestShouldSuggestPathSkipsTransportErrors(t *testing.T) {
	cases := map[string]bool{
		"主机 #17 未配置 SSH 凭据，且 Agent 不在线或版本过旧，无法读取文件": false,
		"SSH 文件通道未初始化": false,
		"读取失败: 无法读取文件: The system cannot find the path specified.": true,
	}
	for msg, want := range cases {
		if got := shouldSuggestPath(fmt.Errorf("%s", msg)); got != want {
			t.Fatalf("shouldSuggestPath(%q)=%v want %v", msg, got, want)
		}
	}
}
