package extmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/pkg"
)

// stdio 型 MCP 客户端：子进程 stdin/stdout 上跑换行分隔的 JSON-RPC。
// 进程以 argv 方式启动（不经过 shell），只注入白名单系统环境变量与用户配置，避免面板主密钥泄露给子进程。
type stdioClient struct {
	srv Server
	env map[string]string

	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lines   chan string
	running atomic.Bool
	proto   string
	seq     int64
}

func newStdioClient(s Server, env map[string]string) (*stdioClient, error) {
	if strings.TrimSpace(s.Command) == "" {
		return nil, fmt.Errorf("stdio 型 Server 缺少 command")
	}
	return &stdioClient{srv: s, env: env, proto: clientProtocolVersion}, nil
}

func (c *stdioClient) nextID() int64 { return atomic.AddInt64(&c.seq, 1) }

func (c *stdioClient) ListTools(ctx context.Context, headers map[string]string) ([]ToolSpec, string, error) {
	_ = headers
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureStart(); err != nil {
		return nil, "", err
	}
	if c.proto == "" {
		return c.initLocked(ctx)
	}
	var out []ToolSpec
	cursor := ""
	for page := 0; page < maxToolsPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.rpc(ctx, "tools/list", params, true)
		if err != nil {
			c.stopLocked()
			return nil, "", err
		}
		var res listToolsResult
		if json.Unmarshal(raw, &res) != nil {
			return nil, "", fmt.Errorf("解析 tools/list 失败")
		}
		for _, t := range res.Tools {
			if t.Name != "" && len(out) < maxToolsTotal {
				out = append(out, t)
			}
		}
		cursor = res.NextCursor
		if cursor == "" {
			break
		}
	}
	return out, c.proto, nil
}

func (c *stdioClient) CallTool(ctx context.Context, name string, args map[string]any, headers map[string]string) (*mcp.ToolResult, error) {
	_ = headers
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureStart(); err != nil {
		return nil, err
	}
	// 新进程尚未 initialize：先握手（对齐 tools/list 的行为）
	if c.proto == "" {
		if _, _, err := c.initLocked(ctx); err != nil {
			c.stopLocked()
			return nil, err
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, true)
	if err != nil {
		c.stopLocked()
		return nil, err
	}
	var res callToolResult
	if json.Unmarshal(raw, &res) != nil {
		return nil, fmt.Errorf("解析 tools/call 结果失败")
	}
	return normalizeCallResult(res), nil
}

func (c *stdioClient) initLocked(ctx context.Context) ([]ToolSpec, string, error) {
	raw, err := c.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": clientProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"clientInfo":      map[string]any{"name": "ZJPanel", "version": buildinfo.Version},
	}, true)
	if err != nil {
		return nil, "", err
	}
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(raw, &initRes)
	if initRes.ProtocolVersion != "" {
		c.proto = initRes.ProtocolVersion
	} else {
		c.proto = clientProtocolVersion
	}
	if err := c.notify(ctx, "notifications/initialized", map[string]any{}); err != nil {
		return nil, "", err
	}
	var out []ToolSpec
	cursor := ""
	for page := 0; page < maxToolsPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.rpc(ctx, "tools/list", params, true)
		if err != nil {
			return nil, "", err
		}
		var res listToolsResult
		if json.Unmarshal(raw, &res) != nil {
			return nil, "", fmt.Errorf("解析 tools/list 失败")
		}
		for _, t := range res.Tools {
			if t.Name != "" && len(out) < maxToolsTotal {
				out = append(out, t)
			}
		}
		cursor = res.NextCursor
		if cursor == "" {
			break
		}
	}
	return out, c.proto, nil
}

func (c *stdioClient) Close(ctx context.Context, headers map[string]string) {
	_ = ctx
	_ = headers
	c.mu.Lock()
	c.stopLocked()
	c.mu.Unlock()
}

func (c *stdioClient) ensureStart() error {
	if c.running.Load() && c.cmd != nil {
		return nil
	}
	c.stopLocked()
	cmd := pkg.Command(c.srv.Command, c.srv.Args...)
	cmd.Dir = c.srv.Cwd
	cmd.Env = childEnv(c.env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("创建 stdin 失败: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("创建 stdout 失败: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("创建 stderr 失败: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 stdio Server 失败: %w", err)
	}
	lines := make(chan string, 256)
	c.cmd = cmd
	c.stdin = stdin
	c.lines = lines
	c.running.Store(true)
	c.proto = ""
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), maxResponseBytes)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			default:
				// 消费端超慢：丢弃一行非关键通知，避免子进程被 stdout 阻塞
			}
		}
		c.running.Store(false)
		close(lines)
	}()
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	return nil
}

func (c *stdioClient) stopLocked() {
	if c.stdin != nil {
		_ = c.stdin.Close()
		c.stdin = nil
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_, _ = c.cmd.Process.Wait()
	}
	c.cmd = nil
	c.lines = nil
	c.running.Store(false)
	c.proto = ""
}

func (c *stdioClient) notify(ctx context.Context, method string, params map[string]any) error {
	body := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		body["params"] = params
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if _, err := fmt.Fprintf(c.stdin, "%s\n", b); err != nil {
		return fmt.Errorf("%w: 写入 stdio 失败: %v", ErrTransport, err)
	}
	return nil
}

func (c *stdioClient) rpc(ctx context.Context, method string, params map[string]any, withID bool) (json.RawMessage, error) {
	if !withID {
		return nil, c.notify(ctx, method, params)
	}
	body := map[string]any{"jsonrpc": "2.0", "method": method, "id": c.nextID()}
	if params != nil {
		body["params"] = params
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(c.stdin, "%s\n", b); err != nil {
		return nil, fmt.Errorf("%w: 写入 stdio 失败: %v", ErrTransport, err)
	}
	id := body["id"]
	deadline := time.NewTimer(timeoutFromCtx(ctx))
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("%w: stdio 响应超时", ErrTransport)
		case line, ok := <-c.lines:
			if !ok {
				return nil, fmt.Errorf("%w: stdio Server 已退出", ErrTransport)
			}
			var resp rpcResponse
			if json.Unmarshal([]byte(line), &resp) != nil {
				continue
			}
			if resp.Method != "" {
				continue // 通知/服务端请求忽略
			}
			if !idEqual(resp.ID, id) {
				continue
			}
			if resp.Error != nil {
				return nil, rpcErrorToErr(resp.Error)
			}
			return resp.Result, nil
		}
	}
}

func timeoutFromCtx(ctx context.Context) time.Duration {
	if dl, ok := ctx.Deadline(); ok {
		d := time.Until(dl)
		if d < time.Second {
			return time.Second
		}
		return d
	}
	return 30 * time.Second
}

func childEnv(overrides map[string]string) []string {
	keep := map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
		"TMPDIR": true, "TMP": true, "TEMP": true, "LANG": true, "LC_ALL": true, "TZ": true,
		// Windows 子进程基础环境（本地开发/测试需要）
		"SystemRoot": true, "WINDIR": true, "COMSPEC": true, "PATHEXT": true,
		"USERPROFILE": true, "HOMEDRIVE": true, "HOMEPATH": true,
		"PROGRAMFILES": true, "PROGRAMFILES(X86)": true, "CommonProgramFiles": true,
		"PROGRAMDATA": true, "APPDATA": true, "LOCALAPPDATA": true,
		// docker-cli 需要；容器内通常由 compose 注入
		"DOCKER_HOST": true,
	}
	vars := map[string]string{}
	for _, kv := range os.Environ() {
		k := kv
		val := ""
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
			val = kv[i+1:]
		}
		if keep[k] {
			vars[k] = val
		}
	}
	for k, v := range overrides {
		vars[k] = v
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(vars))
	for _, k := range keys {
		out = append(out, k+"="+vars[k])
	}
	return out
}
