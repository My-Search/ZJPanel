package fsbrowse

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBrowseListsDirsFirstAndSkipsRootRestriction(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "zdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "afile.bin"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Browse(root, nil)
	if err != nil {
		t.Fatalf("浏览临时目录失败: %v", err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("应列出 2 个条目，实际 %d", len(res.Entries))
	}
	if !res.Entries[0].IsDir || res.Entries[0].Name != "zdir" {
		t.Fatalf("目录应排在文件前面: %+v", res.Entries[0])
	}
	if res.Entries[1].Size != 5 {
		t.Fatalf("文件大小应为 5，实际 %d", res.Entries[1].Size)
	}
	if res.Parent == "" {
		t.Fatal("非根目录应返回上级目录")
	}
	if len(res.Roots) == 0 {
		t.Fatal("应至少返回一个起始根目录")
	}
}

func TestBrowseRespectsFileRoots(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "in")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Browse(sub, []string{root}); err != nil {
		t.Fatalf("根目录内应可浏览: %v", err)
	}
	outside := filepath.Dir(root)
	if _, err := Browse(outside, []string{root}); err == nil {
		t.Fatal("根目录外应被拒绝")
	}
}

func TestBrowseRejectsRelativePath(t *testing.T) {
	if _, err := Browse("relative/dir", nil); err == nil {
		t.Fatal("相对路径应被拒绝")
	}
}

func TestParentOfRootIsEmpty(t *testing.T) {
	root := "/"
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	if got := Parent(root); got != "" {
		t.Fatalf("根目录的上级应为空，实际 %q", got)
	}
}

// Roots 必须返回可用的绝对起点：Windows 上是盘符，其它平台是 /。
func TestRootsAreAbsolute(t *testing.T) {
	roots := Roots()
	if len(roots) == 0 {
		t.Fatal("至少应返回一个起始根目录")
	}
	for _, r := range roots {
		if !filepath.IsAbs(r) {
			t.Fatalf("起始根目录必须是绝对路径: %q", r)
		}
	}
	if _, err := os.Stat(roots[0]); err != nil {
		t.Fatalf("起始根目录应可访问: %q err=%v", roots[0], err)
	}
}
