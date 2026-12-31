package fsops

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestListAndRoots(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "a-sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := List(dir, nil)
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if len(r.Entries) != 2 || !r.Entries[0].IsDir || r.Entries[0].Name != "a-sub" || r.Sep == "" {
		t.Fatalf("List 结果不符合目录在前约定: %+v", r)
	}
	// dir 为空时展开第一个默认起点；起点列表由 ListRoots 提供
	r2, err := List("", []string{dir, filepath.Dir(dir)})
	if err != nil || r2.Path != dir {
		t.Fatalf("默认起点展开异常: %+v %v", r2, err)
	}
	r3, err := ListRoots([]string{dir, filepath.Dir(dir)})
	if err != nil || len(r3.Entries) != 2 || r3.Path != "" {
		t.Fatalf("ListRoots 多起点列表异常: %+v %v", r3, err)
	}
}

func TestTouchDoesNotTruncate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(p, []byte("important data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Touch(p, nil); err != nil {
		t.Fatalf("Touch 失败: %v", err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "important data" {
		t.Fatalf("Touch 不应清空已有内容，实际: %q", b)
	}
	p2 := filepath.Join(dir, "new.txt")
	if err := Touch(p2, nil); err != nil {
		t.Fatalf("Touch 新建失败: %v", err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatal("Touch 应创建新文件")
	}
}

func TestWriteRejectsSymlinkAndPreservesPerm(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.conf")
	if err := os.WriteFile(target, []byte("v1"), 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.conf")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("当前环境不允许创建符号链接: " + err.Error())
	}
	if err := Write(link, "evil", nil); err == nil {
		t.Fatal("应拒绝通过符号链接写入")
	}
	if b, _ := os.ReadFile(target); string(b) != "v1" {
		t.Fatalf("链接目标不应被修改: %q", b)
	}
	if err := Write(target, "v2", nil); err != nil {
		t.Fatalf("Write 失败: %v", err)
	}
	fi, _ := os.Stat(target)
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("应保留原权限 0640，实际 %v", fi.Mode().Perm())
	}
}

func TestReadBinaryAndTruncate(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "a.bin")
	_ = os.WriteFile(bin, []byte("ab\x00cd"), 0o644)
	r, err := Read(bin, nil)
	if err != nil || !r.Binary {
		t.Fatalf("二进制应标记 binary=true: %+v %v", r, err)
	}
	txt := filepath.Join(dir, "big.log")
	_ = os.WriteFile(txt, bytes.Repeat([]byte("x"), maxReadBytes+100), 0o644)
	r2, err := Read(txt, nil)
	if err != nil || !r2.Truncated || r2.Size != maxReadBytes+100 {
		t.Fatalf("大文本截断标记异常: size=%d truncated=%v err=%v", r2.Size, r2.Truncated, err)
	}
	if len(r2.Content) != maxReadBytes {
		t.Fatalf("应截断到 %d 字节，实际 %d", maxReadBytes, len(r2.Content))
	}
}

func TestDeleteGuardAndSymlink(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	_ = os.Mkdir(sub, 0o755)
	keep := filepath.Join(root, "keep.txt")
	_ = os.WriteFile(keep, []byte("keep"), 0o644)
	// 拒绝删除 fileRoots 根目录与系统根目录
	if err := Delete([]string{sub}, []string{sub}); err == nil {
		t.Fatal("不应允许删除 fileRoots 根本身")
	}
	// 删除指向目录的符号链接只删链接本身
	link := filepath.Join(root, "dlink")
	if err := os.Symlink(sub, link); err == nil {
		if err := Delete([]string{link}, nil); err != nil {
			t.Fatalf("删除符号链接失败: %v", err)
		}
		if _, err := os.Stat(sub); err != nil {
			t.Fatal("删除符号链接不应删掉目标目录")
		}
	}
}

func TestFileRootsEscapeBlocked(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()
	roots := []string{allowed}
	if _, err := Stat(outside, roots); err == nil {
		t.Fatal("fileRoots 之外的路径应被拒绝")
	}
	// 通过允许目录内的符号链接指向外部目录也应被拦截
	link := filepath.Join(allowed, "escape")
	if err := os.Symlink(outside, link); err == nil {
		if err := Mkdir(filepath.Join(link, "pwn"), roots); err == nil {
			t.Fatal("不应允许通过符号链接逃逸 fileRoots")
		}
	}
}

func TestCompressDecompressRoundTripAndZipSlip(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "data")
	_ = os.Mkdir(srcDir, 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("hello archive"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "b.txt"), []byte("second"), 0o644)

	for _, format := range []string{"zip", "targz"} {
		ext := ".zip"
		if format == "targz" {
			ext = ".tar.gz"
		}
		arc := filepath.Join(dir, "out"+ext)
		if err := Compress([]string{srcDir}, format, arc, nil); err != nil {
			t.Fatalf("%s Compress 失败: %v", format, err)
		}
		outDir := filepath.Join(dir, "unpacked-"+format)
		_ = os.Mkdir(outDir, 0o755)
		if err := Decompress(arc, outDir, nil); err != nil {
			t.Fatalf("%s Decompress 失败: %v", format, err)
		}
		b, err := os.ReadFile(filepath.Join(outDir, "data", "a.txt"))
		if err != nil || string(b) != "hello archive" {
			t.Fatalf("%s 解压内容不一致: %q %v", format, b, err)
		}
	}

	// 构造带 ../ 穿越条目的恶意 zip
	evilZip := filepath.Join(dir, "evil.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("../evil-escaped.txt")
	_, _ = w.Write([]byte("bad"))
	_ = zw.Close()
	_ = os.WriteFile(evilZip, buf.Bytes(), 0o644)
	safeDir := filepath.Join(dir, "safe")
	_ = os.Mkdir(safeDir, 0o755)
	if err := Decompress(evilZip, safeDir, nil); err == nil {
		t.Fatal("应拦截 zip-slip 路径穿越")
	}
	if _, err := os.Stat(filepath.Join(dir, "evil-escaped.txt")); !os.IsNotExist(err) {
		t.Fatal("恶意文件不应被写到目标目录外")
	}
}
