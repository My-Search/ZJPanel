package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestScanAndWriteDirFrames 扫描 → 写出 → 逐帧解析，验证总字节数与实际写出完全一致，
// 且文件内容与目录结构都被完整表达（面板用 Content-Length 与 SHA256 校验，差一个字节就会失败）。
func TestScanAndWriteDirFrames(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(root, "a.txt"):                "hello",
		filepath.Join(root, "sub", "b.bin"):         "binary-data",
		filepath.Join(root, "sub", "deep", "c.txt"): "",
		filepath.Join(root, "sub", "deep", "d.txt"): "最后一行没有换行",
	}
	for p, c := range files {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 符号链接应被跳过（Windows 上需要权限，失败就跳过该断言）。
	symlinkSkipped := false
	if err := os.Symlink(filepath.Join(root, "a.txt"), filepath.Join(root, "link.txt")); err == nil {
		symlinkSkipped = true
	}

	entries, size, skipped, err := scanTransferDir(root, 10<<20)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	if size <= 0 {
		t.Fatal("总字节数应大于 0")
	}
	if symlinkSkipped && skipped != 1 {
		t.Fatalf("符号链接应被跳过: skipped=%d", skipped)
	}

	var buf bytes.Buffer
	if err := writeDirFrames(&buf, root, entries); err != nil {
		t.Fatalf("写出失败: %v", err)
	}
	if int64(buf.Len()) != size {
		t.Fatalf("预扫描字节数(%d)与实际写出(%d)不一致", size, buf.Len())
	}

	// 解析回帧，核对结构与内容。
	br := bufio.NewReader(bytes.NewReader(buf.Bytes()))
	got := map[string]string{}
	dirs := map[string]bool{}
	sawEnd := false
	for {
		line, rerr := br.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("读取帧失败: %v", rerr)
		}
		var fr dirFrame
		if err := json.Unmarshal(line[:len(line)-1], &fr); err != nil {
			t.Fatalf("帧头解析失败: %v (%q)", err, line)
		}
		if fr.End {
			sawEnd = true
			break
		}
		if fr.Dir {
			dirs[fr.Path] = true
			continue
		}
		body := make([]byte, fr.Size)
		if _, err := io.ReadFull(br, body); err != nil {
			t.Fatalf("读取负载失败: %v", err)
		}
		got[fr.Path] = string(body)
	}
	if !sawEnd {
		t.Fatal("缺少 end 帧")
	}
	if !dirs[""] || !dirs["sub"] || !dirs["sub/deep"] {
		t.Fatalf("目录帧缺失: %v", dirs)
	}
	want := map[string]string{"a.txt": "hello", "sub/b.bin": "binary-data", "sub/deep/c.txt": "", "sub/deep/d.txt": "最后一行没有换行"}
	for p, c := range want {
		if got[p] != c {
			t.Fatalf("文件 %s 内容不符: got=%q want=%q", p, got[p], c)
		}
	}
}

func TestScanTransferDirRejectsOversize(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "big.bin"), bytes.Repeat([]byte("x"), 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := scanTransferDir(root, 100); err == nil {
		t.Fatal("超过上限应报错")
	}
}

func TestSafeRelPath(t *testing.T) {
	ok := map[string]string{
		"":              "",
		"a/b.txt":       filepath.FromSlash("a/b.txt"),
		`a\b.txt`:       filepath.FromSlash("a/b.txt"),
		"./a.txt":       "a.txt",
		"a//b/../c.txt": filepath.FromSlash("a/c.txt"),
	}
	for in, want := range ok {
		got, err := safeRelPath(in)
		if err != nil || got != want {
			t.Fatalf("safeRelPath(%q)=%q,%v 期望 %q", in, got, err, want)
		}
	}
	bad := []string{"../x", "/etc/passwd", `C:\Windows\win.ini`, "a/../../x", "a\x00b"}
	for _, in := range bad {
		if _, err := safeRelPath(in); err == nil {
			t.Fatalf("safeRelPath(%q) 应被拒绝", in)
		}
	}
}

func TestResolveSinkDirPath(t *testing.T) {
	dir := t.TempDir()
	if got, err := resolveSinkDirPath(dir, "pkg"); err != nil || got != filepath.Join(dir, "pkg") {
		t.Fatalf("已存在目录应追加源目录名: got=%q err=%v", got, err)
	}
	explicit := filepath.Join(dir, "target-dir")
	if got, err := resolveSinkDirPath(explicit, "pkg"); err != nil || got != explicit {
		t.Fatalf("显式目录目标应原样保留: got=%q err=%v", got, err)
	}
}
