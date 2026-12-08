package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// 这条测试覆盖跨主机转发的完整控制/数据面：
//
//	DialEntryTCP（入口 Agent）→ 面板 AcceptEntry → relay_accept（目标 Agent）
//	→ ServeTarget 回连 AcceptTarget → 双向字节流（回环 echo 校验）。
//
// 组网功能此前完全没有端到端测试，只有 hello 字段校验；一旦配对/转发某一步
// 写错，只能靠用户实机发现（监听起来了但页面打不开）。
func TestRelayEntryTargetEcho(t *testing.T) {
	echo := startEchoServer(t)
	defer echo.Close()
	echoPort := echo.Addr().(*net.TCPAddr).Port

	var relayURL string
	// 目标 Agent 收到 relay_accept 后按真实 Agent 的方式回连面板并拨本地目标。
	exec := &testRelayExec{onAccept: func(p AcceptParams) {
		go func() {
			_ = ServeTarget(context.Background(), AgentConfig{
				RelayURL: relayURL, Token: "target-token",
			}, p)
		}()
	}}
	lookup := staticSpecLookup{spec: RelaySpec{
		DstHostID: 2, DstAddr: "127.0.0.1", DstPort: echoPort, Proto: "tcp",
	}}
	svc := NewService(exec, lookup)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		h, err := ReadHello(r.Context(), conn)
		if err != nil {
			return
		}
		switch h.Role {
		case "entry":
			_ = svc.AcceptEntry(r.Context(), conn, h, "")
		case "target":
			_ = svc.AcceptTarget(r.Context(), conn, h, 2, "")
		default:
			_ = conn.Close(websocket.StatusPolicyViolation, "bad role")
		}
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()
	relayURL = "ws" + strings.TrimPrefix(ts.URL, "http") + "/relay"

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := DialEntryTCP(ctx, AgentConfig{RelayURL: relayURL, Token: "entry-token"},
		1, 42, RelaySpec{DstHostID: 2, DstAddr: "127.0.0.1", DstPort: echoPort, Proto: "tcp"})
	if err != nil {
		t.Fatalf("入口中继连接失败: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

	// 30KB 接近 io.Copy 单次写入的 32KB 上限，同时覆盖多消息拼回字节流的语义。
	payload := bytes.Repeat([]byte("zj-mesh-"), 3750)[:30000]
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("写入中继失败: %v", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("读取中继回包失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("回包与原数据不一致: got %d bytes, want %d", len(got), len(payload))
	}
}

// testRelayExec 模拟面板侧 agent.Service：处理 relay_accept 时启动目标侧回连。
type testRelayExec struct {
	onAccept func(AcceptParams)
}

func (e *testRelayExec) Online(uint) bool { return true }

func (e *testRelayExec) Exec(hostID uint, kind string, params map[string]any, timeout time.Duration) (ExecResult, error) {
	if kind != "relay_accept" {
		return ExecResult{}, fmt.Errorf("未知指令: %s", kind)
	}
	raw, _ := json.Marshal(params)
	var p AcceptParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return ExecResult{}, err
	}
	e.onAccept(p)
	return ExecResult{OK: true}, nil
}

type staticSpecLookup struct {
	spec RelaySpec
}

func (l staticSpecLookup) AuthorizeEntry(uint, uint) (RelaySpec, error) { return l.spec, nil }

func startEchoServer(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln
}
