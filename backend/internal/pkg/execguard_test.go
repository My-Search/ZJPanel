package pkg

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoDirectExecCommand 防回归：后端非测试代码启动外部进程必须走 pkg.Command /
// pkg.CommandContext（Windows 下统一隐藏控制台窗口），不要直接 exec.Command。
//
// 直接 exec.Command 很容易漏设 SysProcAttr.HideWindow：面板/Agent 以无控制台进程运行时，
// 每次拉起 cmd/sh/docker 都会在用户桌面闪一下黑窗（nginx Running 轮询曾因此每 15s 闪窗）。
// 如确需平台特有能力（如脱离父进程的 DETACHED_PROCESS），在 pkg.Command 之上再改
// SysProcAttr 即可，不要绕过它。
func TestNoDirectExecCommand(t *testing.T) {
	root := filepath.Join("..", "..") // backend/
	// pkg.Command / pkg.CommandContext 的唯一实现处，允许直接调用 exec.Command。
	allowed := map[string]bool{
		filepath.Join("internal", "pkg", "proc.go"): true,
	}
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "vendor", "dist", "dev-data":
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if allowed[rel] {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if strings.Contains(line, "exec.Command(") || strings.Contains(line, "exec.CommandContext(") {
				bad = append(bad, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), i+1, trimmed))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历后端源码失败: %v", err)
	}
	if len(bad) > 0 {
		t.Fatalf("非测试代码中直接使用了 exec.Command，请改用 pkg.Command / pkg.CommandContext：\n%s", strings.Join(bad, "\n"))
	}
}
