package extmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/mcp"
)

// 旧版 MCP HTTP+SSE 客户端：GET 建立事件流，服务端通过 endpoint 事件告知 POST 地址，
// 响应从 SSE 流返回。协议版本 2024-11-05（Streamable HTTP 之前的传输）。
type sseClient struct {
	srv  Server
	http *http.Client

	mu       sync.Mutex // 串行化 initialize/tools 调用与连接生命周期
	endpoint string
	body     io.ReadCloser
	cancel   context.CancelFunc
	proto    string
	seq      int64

	pendingMu sync.Mutex
	pending   map[int64]chan sseReply
	endpointC chan string
	errC      chan error
}

type sseReply struct {
	raw json.RawMessage
	err error
}

func newSSEClient(s Server) (*sseClient, error) {
	hc, err := newHTTPClient(s, 0)
	if err != nil {
		return nil, err
	}
	hc.Timeout = 0 // SSE 是长连接，不能套整体超时；单次调用由 ctx 控制
	return &sseClient{
		srv: s, http: hc, proto: clientProtocolVersion,
		pending: map[int64]chan sseReply{},
	}, nil
}

func (c *sseClient) nextID() int64 { return atomic.AddInt64(&c.seq, 1) }

func (c *sseClient) ListTools(ctx context.Context, headers map[string]string) ([]ToolSpec, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureOpen(ctx, headers); err != nil {
		return nil, "", err
	}
	var out []ToolSpec
	cursor := ""
	for page := 0; page < maxToolsPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.rpc(ctx, "tools/list", params, headers, true)
		if err != nil {
			c.resetLocked()
			return nil, "", err
		}
		var res listToolsResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, "", fmt.Errorf("解析 tools/list 失败: %w", err)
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

func (c *sseClient) CallTool(ctx context.Context, name string, args map[string]any, headers map[string]string) (*mcp.ToolResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureOpen(ctx, headers); err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, headers, true)
	if err != nil {
		c.resetLocked()
		return nil, err
	}
	var res callToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("解析 tools/call 结果失败: %w", err)
	}
	return normalizeCallResult(res), nil
}

func (c *sseClient) Close(ctx context.Context, headers map[string]string) {
	_ = ctx
	_ = headers
	c.mu.Lock()
	c.resetLocked()
	c.http.CloseIdleConnections()
	c.mu.Unlock()
}

func (c *sseClient) ensureOpen(ctx context.Context, headers map[string]string) error {
	if c.endpoint != "" && c.body != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(c.srv.URL), nil)
	if err != nil {
		return err
	}
	applyHTTPHeaders(req, headers)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrTransport, err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := readSnippet(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("鉴权失败（HTTP %d），请检查 Token / 请求头", resp.StatusCode)
		}
		return fmt.Errorf("%w: SSE 建连返回 HTTP %d: %s", ErrTransport, resp.StatusCode, snippet)
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	c.body = resp.Body
	c.cancel = cancel
	c.endpointC = make(chan string, 1)
	c.errC = make(chan error, 1)
	go c.readLoop(streamCtx, resp.Body, c.endpointC, c.errC)
	select {
	case ep := <-c.endpointC:
		u, err := url.Parse(ep)
		if err != nil {
			c.resetLocked()
			return fmt.Errorf("SSE endpoint 非法: %w", err)
		}
		if !u.IsAbs() {
			base, _ := url.Parse(strings.TrimSpace(c.srv.URL))
			u = base.ResolveReference(u)
		}
		c.endpoint = u.String()
	case err := <-c.errC:
		c.resetLocked()
		if err == nil {
			err = fmt.Errorf("SSE 流在收到 endpoint 前结束")
		}
		return fmt.Errorf("%w: %v", ErrTransport, err)
	case <-ctx.Done():
		c.resetLocked()
		return ctx.Err()
	}
	raw, err := c.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"clientInfo":      map[string]any{"name": "ZJPanel", "version": buildinfo.Version},
	}, headers, true)
	if err != nil {
		c.resetLocked()
		return err
	}
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(raw, &initRes)
	if initRes.ProtocolVersion != "" {
		c.proto = initRes.ProtocolVersion
	}
	_, _ = c.rpc(ctx, "notifications/initialized", map[string]any{}, headers, false)
	return nil
}

func (c *sseClient) rpc(ctx context.Context, method string, params map[string]any, headers map[string]string, withID bool) (json.RawMessage, error) {
	body := map[string]any{"jsonrpc": "2.0", "method": method}
	var id int64
	if withID {
		id = c.nextID()
		body["id"] = id
	}
	if params != nil {
		body["params"] = params
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	ch := make(chan sseReply, 1)
	if withID {
		c.pendingMu.Lock()
		c.pending[id] = ch
		c.pendingMu.Unlock()
		defer func() {
			c.pendingMu.Lock()
			delete(c.pending, id)
			c.pendingMu.Unlock()
		}()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	applyHTTPHeaders(req, headers)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrTransport, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errSessionExpired
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("鉴权失败（HTTP %d），请检查 Token / 请求头", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, fmt.Errorf("%w: 服务端返回 HTTP %d", ErrTransport, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("服务端返回 HTTP %d: %s", resp.StatusCode, readSnippet(resp.Body))
	}
	if !withID {
		return nil, nil
	}
	// 少数服务端会在 POST 直接返回 JSON（而不是走 SSE）；兼容处理
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "application/json") {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		if len(data) > 0 {
			if raw, derr := decodeRPC(data, id); derr == nil {
				return raw, nil
			}
		}
	}
	select {
	case reply := <-ch:
		return reply.raw, reply.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *sseClient) readLoop(ctx context.Context, r io.Reader, endpointC chan<- string, errC chan<- error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxResponseBytes)
	var event string
	var data []string
	dispatch := func() error {
		if len(data) == 0 {
			event = ""
			return nil
		}
		payload := strings.Join(data, "\n")
		eventName := event
		event = ""
		data = nil
		switch eventName {
		case "endpoint":
			select {
			case endpointC <- payload:
			default:
			}
			return nil
		case "message", "":
			var probe struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *rpcError       `json:"error"`
			}
			if json.Unmarshal([]byte(payload), &probe) != nil {
				return nil
			}
			if probe.Method != "" || len(probe.ID) == 0 {
				return nil // 通知/服务端请求：忽略
			}
			var id int64
			if err := json.Unmarshal(probe.ID, &id); err != nil {
				return nil
			}
			c.pendingMu.Lock()
			ch := c.pending[id]
			c.pendingMu.Unlock()
			if ch == nil {
				return nil
			}
			reply := sseReply{raw: probe.Result}
			if probe.Error != nil {
				reply.err = rpcErrorToErr(probe.Error)
			}
			select {
			case ch <- reply:
			default:
			}
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				select {
				case errC <- err:
				default:
				}
				return
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	_ = dispatch()
	select {
	case errC <- sc.Err():
	default:
	}
	c.pendingMu.Lock()
	for _, ch := range c.pending {
		select {
		case ch <- sseReply{err: fmt.Errorf("%w: SSE 流已结束", ErrTransport)}:
		default:
		}
	}
	c.pendingMu.Unlock()
	_ = ctx
}

func (c *sseClient) resetLocked() {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	if c.body != nil {
		_ = c.body.Close()
		c.body = nil
	}
	c.endpoint = ""
	c.srv.URL = strings.TrimSpace(c.srv.URL)
	c.http.Timeout = 0
}

func applyHTTPHeaders(req *http.Request, headers map[string]string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		req.Header.Set(k, v)
	}
}
