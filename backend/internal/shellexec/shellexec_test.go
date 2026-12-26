package shellexec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithEnvDefaultsFillsMissingAndEmpty(t *testing.T) {
	got := withEnvDefaults(
		[]string{"HOME=", "PATH=/usr/bin", "USER=alice"},
		[]envDefault{
			{key: "HOME", value: "/root"},
			{key: "USER", value: "root"},
			{key: "LOGNAME", value: "root"},
			{key: "EMPTY", value: ""},
		},
	)
	want := map[string]string{
		"HOME":    "/root",
		"PATH":    "/usr/bin",
		"USER":    "alice",
		"LOGNAME": "root",
	}
	for _, kv := range got {
		k, v, _ := strings.Cut(kv, "=")
		if _, ok := want[k]; ok {
			if want[k] != v {
				t.Fatalf("%s=%q，期望 %q", k, v, want[k])
			}
			delete(want, k)
		}
	}
	if len(want) != 0 {
		t.Fatalf("环境变量未补齐: %v（得到 %v）", want, got)
	}
}

func TestWithEnvDefaultsDoesNotDuplicateKeys(t *testing.T) {
	got := withEnvDefaults([]string{"HOME=/x", "HOME=/y"}, []envDefault{{key: "HOME", value: "/root"}})
	if strings.Count(strings.Join(got, "\n"), "HOME=") != 2 || strings.Join(got, ",") != "HOME=/x,HOME=/y" {
		t.Fatalf("已有环境变量应原样保留: %v", got)
	}
}

func TestNewRejectsEmptyCommand(t *testing.T) {
	if _, err := New("   ", "", ""); err == nil {
		t.Fatal("空命令必须被拒绝")
	}
}

// 未知外壳必须明确报错：静默回退成另一种外壳会让 && / 管道 / 重定向的语义悄悄变化。
func TestNewRejectsUnknownShell(t *testing.T) {
	_, err := New("echo hi", "csh", "")
	if err == nil || !strings.Contains(err.Error(), "csh") {
		t.Fatalf("未知外壳应报错并带上外壳名，得到 %v", err)
	}
}

// 平台默认外壳必须可执行（不需要额外安装）：直接跑一次拿输出。
func TestNewDefaultRuns(t *testing.T) {
	cmd, err := New("echo shellexec-ok", "", "")
	if err != nil {
		t.Fatalf("构造默认外壳命令失败: %v", err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("执行失败: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "shellexec-ok") {
		t.Fatalf("输出不符: %q", out)
	}
}

// cwd 必须生效：20 个字的命令里最容易踩的坑就是 cd 没传到子进程。
func TestNewCwdApplies(t *testing.T) {
	dir := t.TempDir()
	// 子目录名带标记，断言不依赖临时目录本身的随机命名。
	marker := filepath.Join(dir, "shellexec-cwd-test")
	if err := os.MkdirAll(marker, 0o755); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}
	cmd, err := New(printCwdCommand(), "", marker)
	if err != nil {
		t.Fatalf("构造命令失败: %v", err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("执行失败: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "shellexec-cwd-test") {
		t.Fatalf("cwd 未生效（应输出临时目录路径）: %q", out)
	}
}
