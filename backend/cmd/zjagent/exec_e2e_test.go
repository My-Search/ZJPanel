package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// execScript 一次「假面板」回放：按顺序给 Agent 下发 frames，然后收集 Agent 回传的输出/退出码。
type execScript struct {
	frames []map[string]any
	// gap 每条帧之间的间隔（取消类用例需要让命令真正跑起来再发 cancel）。
	gap time.Duration
}

type execResult struct {
	out    string
	code   int
	errMsg string
}

// runExecScript 用真实 WebSocket 起一个最小面板，验证 Agent 侧 exec 数据面。
func runExecScript(t *testing.T, script execScript) execResult {
	t.Helper()
	done := make(chan execResult, 1)
	failed := make(chan string, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil { // hello
			return
		}
		go func() {
			for _, f := range script.frames {
				if script.gap > 0 {
					time.Sleep(script.gap)
				}
				b, err := json.Marshal(f)
				if err != nil {
					return
				}
				if err := c.Write(ctx, websocket.MessageText, b); err != nil {
					return
				}
			}
		}()

		var out strings.Builder
		var res execResult
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				failed <- "连接在读结果前结束: " + err.Error()
				return
			}
			var msg map[string]any
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch str(msg["type"]) {
			case "exec_output":
				raw, err := base64.StdEncoding.DecodeString(str(msg["data"]))
				if err != nil {
					failed <- "输出不是合法 base64"
					return
				}
				out.Write(raw)
			case "exec_exit":
				res.out = out.String()
				res.code = int(num(msg["code"]))
				res.errMsg = str(msg["error"])
				done <- res
				return
			}
		}
	}))
	defer srv.Close()

	cl := &client{cfg: config{Panel: srv.URL, Token: "test-token"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = cl.connect(ctx) }()

	select {
	case res := <-done:
		return res
	case msg := <-failed:
		t.Fatalf("Agent 未回传 exec_exit: %s", msg)
	case <-time.After(30 * time.Second):
		t.Fatal("等待 exec_exit 超时")
	}
	return execResult{}
}

// 命令输出必须流式回传、退出码为 0，且 stdout 与 stderr 合并成一路。
func TestExecStartStreamsOutput(t *testing.T) {
	res := runExecScript(t, execScript{frames: []map[string]any{{
		"type": "exec_start", "id": "e1", "command": "echo agent-exec-ok && echo agent-exec-err 1>&2",
	}}})
	if res.code != 0 || res.errMsg != "" {
		t.Fatalf("退出码应为 0 且无错误: code=%d err=%q", res.code, res.errMsg)
	}
	if !strings.Contains(res.out, "agent-exec-ok") || !strings.Contains(res.out, "agent-exec-err") {
		t.Fatalf("stdout/stderr 都应回传: %q", res.out)
	}
}

// 非零退出必须原样带回退出码（模型据此判断命令成败），不能变成连接错误。
func TestExecStartNonZeroExit(t *testing.T) {
	res := runExecScript(t, execScript{frames: []map[string]any{{
		"type": "exec_start", "id": "e2", "command": "exit 7",
	}}})
	if res.code != 7 || res.errMsg != "" {
		t.Fatalf("退出码应为 7 且无错误: code=%d err=%q", res.code, res.errMsg)
	}
}

// 取消必须真的终止命令：Agent 要尽早回 exec_exit，而不是等命令自己跑完。
func TestExecCancelKillsProcess(t *testing.T) {
	longCmd := "sleep 30"
	if runtime.GOOS == "windows" {
		longCmd = "ping -n 30 127.0.0.1"
	}
	start := time.Now()
	res := runExecScript(t, execScript{gap: 300 * time.Millisecond, frames: []map[string]any{
		{"type": "exec_start", "id": "e3", "command": longCmd},
		{"type": "exec_cancel", "id": "e3"},
	}})
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("取消后命令没有及时结束（%s）", elapsed)
	}
	if res.code == 0 {
		t.Fatalf("被取消的命令不应以 0 退出: %+v", res)
	}
}

// 同一 ID 重复启动必须拒绝：面板侧一个 ID 只能对应一次执行。
// 第二次 exec_start 会立即回「执行会话 ID 重复」，而不是把后一条命令也跑起来。
func TestExecDuplicateIDRejected(t *testing.T) {
	longCmd := "sleep 30"
	if runtime.GOOS == "windows" {
		longCmd = "ping -n 30 127.0.0.1"
	}
	res := runExecScript(t, execScript{gap: 300 * time.Millisecond, frames: []map[string]any{
		{"type": "exec_start", "id": "e4", "command": longCmd},
		{"type": "exec_start", "id": "e4", "command": "echo second"},
	}})
	if !strings.Contains(res.errMsg, "重复") {
		t.Fatalf("重复 ID 应被拒绝并回错误: %+v", res)
	}
}
