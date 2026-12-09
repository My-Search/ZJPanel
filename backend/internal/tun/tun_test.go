// 跨平台可测的纯逻辑：MTU 归一化与外部命令包装。
//
// 为什么值得测：三层隧道的 MTU 取值直接影响能否承载 TLS 握手与是否触发底层分片，
// 而 normalizeMTU 的三条分支（过小兜底 / 过大钳制 / 正常透传）只要错一条，
// 隧道表现为「能建起来但大包不通」，现场极难定位。run 的错误包装则决定了
// 各平台网卡配置失败时能否把 ip/netsh/ifconfig 的 stderr 带出来给运维看。
package tun

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizeMTU(t *testing.T) {
	cases := []struct {
		name string
		in   int
		want int
	}{
		{"过小兜底为默认值", 500, DefaultMTU},
		{"零值兜底为默认值", 0, DefaultMTU},
		{"负值兜底为默认值", -1, DefaultMTU},
		{"刚好在合法下界", 576, 576},
		{"隧道常用值原样保留", 1420, 1420},
		{"恰好到上界", 9000, 9000},
		{"过大钳制到 9000", 65535, 9000},
	}
	for _, c := range cases {
		if got := normalizeMTU(c.in); got != c.want {
			t.Errorf("%s: normalizeMTU(%d) = %d, want %d", c.name, c.in, got, c.want)
		}
	}
}

// stubExec 替换 execCommand，记录被调用参数并返回预设输出/错误。
func stubExec(t *testing.T, out string, err error) *[]string {
	t.Helper()
	var calls []string
	orig := execCommand
	execCommand = func(name string, args ...string) (string, error) {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		return out, err
	}
	t.Cleanup(func() { execCommand = orig })
	return &calls
}

func TestRunSuccess(t *testing.T) {
	calls := stubExec(t, "ok\n", nil)
	if err := run("ip", "link", "set", "zj0", "up"); err != nil {
		t.Fatalf("命令成功时不应报错: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != "ip link set zj0 up" {
		t.Errorf("应当把完整命令传给底层执行器, 实际 %v", *calls)
	}
}

// 失败时必须把命令全文与 stderr 输出带进错误，否则运维只看到 exit status。
func TestRunWrapsStderr(t *testing.T) {
	stubExec(t, "  RTNETLINK answers: Operation not permitted\n", errors.New("exit status 2"))

	err := run("ip", "route", "add", "10.10.0.0/24", "dev", "zj0")
	if err == nil {
		t.Fatal("命令失败时应当返回错误")
	}
	msg := err.Error()
	if !strings.Contains(msg, "ip route add 10.10.0.0/24 dev zj0") {
		t.Errorf("错误应包含完整命令, 实际: %s", msg)
	}
	if !strings.Contains(msg, "Operation not permitted") {
		t.Errorf("错误应包含 stderr 输出, 实际: %s", msg)
	}
	// 输出被 TrimSpace 清理过，不应残留换行把错误信息断成多行。
	if strings.Contains(msg, "\n") {
		t.Errorf("错误信息不应残留换行: %q", msg)
	}
}

// 无 stderr 输出时回退到 error 文本，不能拼出空白的「失败:  」。
func TestRunFallsBackToErrText(t *testing.T) {
	stubExec(t, "   \n", errors.New("exit status 1"))

	err := run("netsh")
	if err == nil {
		t.Fatal("命令失败时应当返回错误")
	}
	if !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("stderr 为空时应回退到 error 文本, 实际: %s", err.Error())
	}
}

func TestMissingCmdErr(t *testing.T) {
	// 带提示时两个信息都要出现。
	err := missingCmdErr("ip", "安装 iproute2")
	if err == nil {
		t.Fatal("应当返回错误")
	}
	for _, want := range []string{"ip", "iproute2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应包含 %q, 实际: %s", want, err.Error())
		}
	}

	// 无提示时不应留下空的冒号尾巴。
	bare := missingCmdErr("netsh", "   ")
	if strings.HasSuffix(strings.TrimSpace(bare.Error()), "：") ||
		strings.HasSuffix(strings.TrimSpace(bare.Error()), ":") {
		t.Errorf("空提示不应留下分隔符, 实际: %s", bare.Error())
	}
}

// Platform 只在三平台返回可用，其余平台必须给出原因（面板据此提示）。
func TestPlatform(t *testing.T) {
	ok, reason := Platform()
	switch runtime.GOOS {
	case "linux", "windows", "darwin":
		if !ok {
			t.Errorf("%s 应支持 TUN, 实际 ok=false reason=%q", runtime.GOOS, reason)
		}
	default:
		if ok {
			t.Errorf("%s 不应支持 TUN", runtime.GOOS)
		}
		if reason == "" {
			t.Errorf("%s 不支持时必须给出原因", runtime.GOOS)
		}
	}
}