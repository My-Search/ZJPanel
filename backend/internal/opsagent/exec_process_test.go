package opsagent

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/model"
)

// 既没有 Agent 也没有 SSH 凭据时，错误必须指向「怎么修」（装 Agent / 补凭据），
// 而不是以前那句「Agent 托管主机 host_exec 不可用」的误导。
func TestStartHostProcessNoChannel(t *testing.T) {
	s := &Service{}
	_, err := s.startHostProcess(model.SshHost{ID: 3, Name: "web-01", AuthType: "none"}, "echo hi", "")
	if err == nil || !strings.Contains(err.Error(), "Agent 不在线") {
		t.Fatalf("无可用通道时应报明确的选路错误，得到 %v", err)
	}
}

// 内置本机在面板进程内执行：命令跑通、输出合并、退出码正确。
func TestStartHostProcessLocalRuns(t *testing.T) {
	s := &Service{}
	proc, err := s.startHostProcess(model.SshHost{ID: 1, Name: "本机", Local: true}, "echo local-ok", "")
	if err != nil {
		t.Fatalf("本机执行启动失败: %v", err)
	}
	code, err := proc.wait()
	if err != nil || code != 0 {
		t.Fatalf("本机执行应成功: code=%d err=%v", code, err)
	}
	if !strings.Contains(proc.output().snapshot(), "local-ok") {
		t.Fatalf("输出未收集到命令结果: %q", proc.output().snapshot())
	}
}

// 非零退出是有效结果（stdout/stderr 仍要回给模型），不能当成「启动失败」。
func TestLocalCommandNonZeroExitIsResult(t *testing.T) {
	s := &Service{}
	proc, err := s.startHostProcess(model.SshHost{ID: 1, Name: "本机", Local: true}, "exit 3", "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	code, err := proc.wait()
	if err != nil {
		t.Fatalf("非零退出不应返回启动错误: %v", err)
	}
	if code != 3 {
		t.Fatalf("退出码应为 3，得到 %d", code)
	}
}

// 取消必须真的把进程树杀掉并让等待方返回：否则 host_exec 的 cancel 只是改了状态。
func TestLocalCommandProcessCancel(t *testing.T) {
	longCmd := "sleep 30"
	if runtime.GOOS == "windows" {
		// Windows 没有 sleep；用几乎不产生输出的长命令避免刷缓冲。
		longCmd = "ping -n 30 127.0.0.1"
	}
	proc, err := startLocalCommandProcess(longCmd, "")
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	proc.stop()
	done := make(chan struct{})
	go func() {
		_, _ = proc.wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("取消后等待方未返回（进程树可能没被杀掉）")
	}
}

func TestWrapShellCommand(t *testing.T) {
	cases := []struct {
		name             string
		hostOS, cmd, sh  string
		want, wantErrSub string
	}{
		{name: "默认不套壳", hostOS: "linux", cmd: "echo hi", sh: "", want: "echo hi"},
		{name: "unix bash", hostOS: "linux", cmd: "echo hi", sh: "bash", want: `bash -lc "echo hi"`},
		{name: "windows powershell", hostOS: "windows", cmd: "echo hi", sh: "powershell",
			want: `powershell.exe -NoProfile -NonInteractive -Command "echo hi"`},
		{name: "windows 用 cmd", hostOS: "windows", cmd: "echo hi", sh: "cmd", want: `cmd.exe /d /s /c "echo hi"`},
		{name: "平台不符要报错", hostOS: "windows", cmd: "echo hi", sh: "bash", wantErrSub: "Windows"},
		{name: "未知外壳要报错", hostOS: "linux", cmd: "echo hi", sh: "zsh", wantErrSub: "zsh"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := wrapShellCommand(c.hostOS, c.cmd, c.sh)
			if c.wantErrSub != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErrSub) {
					t.Fatalf("应报错并提到 %q，得到 %v", c.wantErrSub, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if got != c.want {
				t.Fatalf("包裹结果不符\n got: %s\nwant: %s", got, c.want)
			}
		})
	}
}
