package plugin

import (
	"os/exec"
	goruntime "runtime"
	"strings"
	"testing"
)

func TestPosixQuote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "''"},
		{"abc", "'abc'"},
		{"a'b", `'a'\''b'`},
		{"cd /opt/x && bash update.sh", `'cd /opt/x && bash update.sh'`},
	}
	for _, c := range cases {
		if got := posixQuote(c.in); got != c.want {
			t.Errorf("posixQuote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 包装层必须：命令原样交给登录 shell、pid 先落盘、退出码透传、结束后清理 pid 文件。
// 不能 exec 登录 shell，否则清理语句永远执行不到。
func TestWrapRemoteExec(t *testing.T) {
	cmd := "cd '/opt/ai-rss-hub' && bash update.sh"
	pidfile := "/tmp/zjpanel-exec-0123456789abcdef.pid"
	got := wrapRemoteExec(cmd, pidfile)

	if !strings.Contains(got, "ZJ_EXEC_CMD="+posixQuote(cmd)) {
		t.Fatalf("命令未按原样传入: %s", got)
	}
	if !strings.Contains(got, "ZJ_EXEC_PID="+posixQuote(pidfile)) {
		t.Fatalf("pid 文件未传入: %s", got)
	}
	writeAt := strings.Index(got, `"$$" > "$ZJ_EXEC_PID"`)
	runAt := strings.Index(got, `bash -lc "$ZJ_EXEC_CMD"`)
	if writeAt < 0 || runAt < 0 || writeAt > runAt {
		t.Fatalf("必须先写 pid 再执行命令: %s", got)
	}
	if strings.Contains(got, "exec bash") || strings.Contains(got, "exec sh") {
		t.Fatalf("包装层不能 exec，否则清理 pid 与收尾语句不会执行: %s", got)
	}
	if !strings.Contains(got, `exit "$rc"`) {
		t.Fatalf("必须透传远端退出码: %s", got)
	}
	assertShSyntax(t, got)
}

// 回收脚本必须按 pid/ppid 关系收集整棵进程树（不依赖进程组），先 TERM、超时再 KILL，
// 并且等到所有进程真的退出才结束——否则下一次执行会和残留部署撞锁。
func TestKillRemoteExec(t *testing.T) {
	got := killRemoteExec("/tmp/zjpanel-exec-0123456789abcdef.pid", remoteExecGraceSec)

	for _, want := range []string{
		`kill -TERM $all`,
		`kill -KILL $all`,
		`ps -eo pid=,ppid=`,
		`kill -0 "$x"`,
		"/tmp/zjpanel-exec-0123456789abcdef.pid",
		"sleep 1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("回收脚本缺少 %q: %s", want, got)
		}
	}
	if strings.Contains(got, "kill -TERM -") || strings.Contains(got, "kill -KILL -") {
		t.Fatalf("不应按进程组号杀（包装层没有 setsid，pgid 不可信）: %s", got)
	}
	assertShSyntax(t, got)
}

// assertShSyntax 用 sh -n 做语法检查；Windows 上没有可用的 bash 时跳过。
func assertShSyntax(t *testing.T, script string) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("Windows 上没有可用的 bash，跳过 shell 语法检查")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash 不存在，跳过 shell 语法检查")
	}
	cmd := exec.Command(bash, "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shell 语法错误: %v\n%s\n脚本:\n%s", err, out, script)
	}
}
