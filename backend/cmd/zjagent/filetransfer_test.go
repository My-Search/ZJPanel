package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSinkPath(t *testing.T) {
	dir := t.TempDir()
	if got, err := resolveSinkPath(dir, "a.bin"); err != nil || got != filepath.Join(dir, "a.bin") {
		t.Fatalf("目录目标应追加文件名: got=%q err=%v", got, err)
	}
	file := filepath.Join(dir, "explicit.bin")
	if got, err := resolveSinkPath(file, "a.bin"); err != nil || got != file {
		t.Fatalf("显式文件目标应原样保留: got=%q err=%v", got, err)
	}
	if got, err := resolveSinkPath(dir+string(os.PathSeparator), "a.bin"); err != nil || got != filepath.Join(dir, "a.bin") {
		t.Fatalf("尾分隔符应视为目录: got=%q err=%v", got, err)
	}
}

func TestValidateTransferPathRoots(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "ok.bin")
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateTransferPath(inside, false, []string{root}); err != nil {
		t.Fatalf("根目录内路径应通过: %v", err)
	}
	outside := filepath.Join(root, "..", "outside.bin")
	if err := validateTransferPath(outside, false, []string{root}); err == nil {
		t.Fatal("根目录外路径应被拒绝")
	}
}

func TestEffectiveMaxBytes(t *testing.T) {
	if got := effectiveMaxBytes(config{}, 0); got != defaultMaxTransferBytes() {
		t.Fatalf("默认上限=%d", got)
	}
	if got := effectiveMaxBytes(config{}, 123); got != 123 {
		t.Fatalf("面板上限应生效: %d", got)
	}
	if got := effectiveMaxBytes(config{MaxTransferBytes: 10}, 123); got != 10 {
		t.Fatalf("本地上限应更严格: %d", got)
	}
	if got := effectiveMaxBytes(config{MaxTransferBytes: 10}, 0); got != 10 {
		t.Fatalf("请求缺省时应使用本地上限: %d", got)
	}
}
