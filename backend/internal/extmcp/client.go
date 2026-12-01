package extmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/mcp"
)

// MCP Streamable HTTP 客户端（手写最小实现，与 internal/mcp 的哲学一致）。
// 只实现 tools 能力：initialize / notifications/initialized / tools/list / tools/call。
// 会话过期（携带 Mcp-Session-Id 的请求返回 404）时自动重新 initialize 并重放一次。

const (
	clientProtocolVersion = "2025-06-18"
	maxResponseBytes      = 4 << 20
	maxToolsPages         = 5
	maxToolsTotal         = 500
)

// ErrTransport 网络/5xx 类失败（供 Provider 计熔断；RPC 业务错误不计数）。
var ErrTransport = errors.New("外部 MCP 网络错误")

// ErrToolNotFound 远端明确返回「工具不存在」（-32602）：Provider 刷新一次清单后提示重试。
var ErrToolNotFound = errors.New("外部 MCP 工具不存在")

func rpcErrorToErr(e *rpcError) error {
	if e == nil {
		return nil
	}
	if e.Code == -32602 {
		return fmt.Errorf("%w: %s", ErrToolNotFound, e.Message)
	}
	return fmt.Errorf("远端错误 %d: %s", e.Code, e.Message)
}

// errSessionExpired 内部标记：HTTP 404 且持有会话 ID。
var errSessionExpired = errors.New("mcp session expired")

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// ToolSpec tools/list 返回的单个工具（annotations 仅作前端预填建议，不作授权依据）。
type ToolSpec struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint    bool `json:"readOnlyHint"`
		DestructiveHint bool `json:"destructiveHint"`
		IdempotentHint  bool `json:"idempotentHint"`
	} `json:"annotations"`
}

type listToolsResult struct {
	Tools      []ToolSpec `json:"tools"`
	NextCursor string     `json:"nextCursor"`
}

type resourceContent struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType"`
	Text     string `json:"text"`
	Blob     string `json:"blob"`
}

type callContent struct {
	Type     string           `json:"type"`
	Text     string           `json:"text"`
	Data     string           `json:"data"`
	MimeType string           `json:"mimeType"`
	URI      string           `json:"uri"`
	Name     string           `json:"name"`
	Resource *resourceContent `json:"resource"`
}

type callToolResult struct {
	Content           []callContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

type client struct {
	srv  Server
	http *http.Client

	mu          sync.Mutex
	sessionID   string
	proto       string
	initialized bool
	seq         int64
}

func newStreamableClient(s Server) (*client, error) {
	hc, err := newHTTPClient(s, time.Duration(s.TimeoutSec)*time.Second)
	if err != nil {
		return nil, err
	}
	return &client{srv: s, http: hc, proto: clientProtocolVersion}, nil
}

func (c *client) nextID() int64 { return atomic.AddInt64(&c.seq, 1) }

// ListTools 拉全量工具清单（分页游标最多 5 页 / 500 个）。
func (c *client) ListTools(ctx context.Context, headers map[string]string) ([]ToolSpec, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureInit(ctx, headers); err != nil {
		return nil, "", err
	}
	var out []ToolSpec
	cursor := ""
	for page := 0; page < maxToolsPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.rpcLocked(ctx, "tools/list", params, headers, true)
		if err != nil {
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

// CallTool 调用工具；网络/5xx 不自动重试（避免重复副作用），仅会话过期会重放一次。
func (c *client) CallTool(ctx context.Context, name string, args map[string]any, headers map[string]string) (*mcp.ToolResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureInit(ctx, headers); err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.rpcLocked(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, headers, true)
	if err != nil {
		return nil, err
	}
	var res callToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("解析 tools/call 结果失败: %w", err)
	}
	return normalizeCallResult(res), nil
}

// Close 尽力释放远端会话（DELETE），失败忽略。
func (c *client) Close(ctx context.Context, headers map[string]string) {
	c.mu.Lock()
	session := c.sessionID
	c.initialized = false
	c.sessionID = ""
	c.mu.Unlock()
	if session == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimSpace(c.srv.URL), nil)
	if err != nil {
		return
	}
	c.applyHeaders(req, headers)
	req.Header.Set("Mcp-Session-Id", session)
	resp, err := c.http.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
}

func (c *client) ensureInit(ctx context.Context, headers map[string]string) error {
	if c.initialized {
		return nil
	}
	raw, hdr, err := c.post(ctx, "initialize", map[string]any{
		"protocolVersion": clientProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"clientInfo":      map[string]any{"name": "ZJPanel", "version": buildinfo.Version},
	}, headers, true)
	if err != nil {
		return err
	}
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.ProtocolVersion != "" {
		c.proto = res.ProtocolVersion
	}
	c.sessionID = hdr.Get("Mcp-Session-Id")
	c.initialized = true
	// 通知：部分服务端对未实现的通知返回 4xx，忽略即可（不影响后续调用）
	_, _, _ = c.post(ctx, "notifications/initialized", map[string]any{}, headers, false)
	return nil
}

// rpcLocked 发送请求；会话过期时重建并重放一次。
func (c *client) rpcLocked(ctx context.Context, method string, params map[string]any, headers map[string]string, withID bool) (json.RawMessage, error) {
	raw, _, err := c.post(ctx, method, params, headers, withID)
	if err == nil {
		return raw, nil
	}
	if !errors.Is(err, errSessionExpired) {
		return nil, err
	}
	// 远端重启/会话超时：清空旧会话，重新握手后重放一次
	c.initialized = false
	c.sessionID = ""
	if ierr := c.ensureInit(ctx, headers); ierr != nil {
		return nil, ierr
	}
	raw, _, err = c.post(ctx, method, params, headers, withID)
	if err != nil {
		if errors.Is(err, errSessionExpired) {
			return nil, fmt.Errorf("远端 MCP 会话多次失效，请检查服务端状态")
		}
		return nil, err
	}
	return raw, nil
}

// post 发一次 JSON-RPC 请求（withID=false 为通知）。返回结果与响应头。
func (c *client) post(ctx context.Context, method string, params map[string]any, headers map[string]string, withID bool) (json.RawMessage, http.Header, error) {
	body := map[string]any{"jsonrpc": "2.0", "method": method}
	if withID {
		body["id"] = c.nextID()
	}
	if params != nil {
		body["params"] = params
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(c.srv.URL), bytes.NewReader(b))
	if err != nil {
		return nil, nil, err
	}
	c.applyHeaders(req, headers)
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	if c.initialized {
		req.Header.Set("MCP-Protocol-Version", c.proto)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err() // 调用方主动取消（停止/立即发送）
		}
		return nil, nil, fmt.Errorf("%w: %v", ErrTransport, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && c.sessionID != "" {
		return nil, resp.Header, errSessionExpired
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, resp.Header, fmt.Errorf("鉴权失败（HTTP %d），请检查 Token / 请求头", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, resp.Header, fmt.Errorf("%w: 服务端返回 HTTP %d", ErrTransport, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		snippet := readSnippet(resp.Body)
		return nil, resp.Header, fmt.Errorf("服务端返回 HTTP %d: %s", resp.StatusCode, snippet)
	}
	if !withID {
		return nil, resp.Header, nil
	}
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		raw, err := readSSEResult(resp.Body, body["id"])
		return raw, resp.Header, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, resp.Header, fmt.Errorf("%w: 读取响应失败: %v", ErrTransport, err)
	}
	if len(data) > maxResponseBytes {
		return nil, resp.Header, fmt.Errorf("响应超过 %dMB 上限", maxResponseBytes>>20)
	}
	raw, err := decodeRPC(data, body["id"])
	return raw, resp.Header, err
}

func (c *client) applyHeaders(req *http.Request, headers map[string]string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		req.Header.Set(k, v)
	}
}

// decodeRPC 解析普通 JSON 响应，匹配请求 id。
func decodeRPC(data []byte, wantID any) (json.RawMessage, error) {
	var resp rpcResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("解析 JSON-RPC 响应失败: %w", err)
	}
	if resp.Error != nil {
		return nil, rpcErrorToErr(resp.Error)
	}
	if !idEqual(resp.ID, wantID) {
		return nil, fmt.Errorf("响应 id 不匹配")
	}
	return resp.Result, nil
}

// readSSEResult 消费 SSE 事件流，返回与请求 id 匹配的 result；忽略通知与 server→client 请求。
func readSSEResult(r io.Reader, wantID any) (json.RawMessage, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxResponseBytes)
	var dataLines []string
	dispatch := func() (json.RawMessage, bool, error) {
		if len(dataLines) == 0 {
			return nil, false, nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		var probe struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		if json.Unmarshal([]byte(payload), &probe) != nil {
			return nil, false, nil
		}
		if probe.Method != "" {
			return nil, false, nil // 通知或 server→client 请求：本客户端不支持采样，直接忽略
		}
		if !idEqual(probe.ID, wantID) {
			return nil, false, nil
		}
		if probe.Error != nil {
			return nil, true, rpcErrorToErr(probe.Error)
		}
		return probe.Result, true, nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if raw, ok, err := dispatch(); err != nil {
				return nil, err
			} else if ok {
				return raw, nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: 读取 SSE 失败: %v", ErrTransport, err)
	}
	// 流结束仍未匹配到响应（部分服务端不带空行结尾）
	if raw, ok, err := dispatch(); err != nil {
		return nil, err
	} else if ok {
		return raw, nil
	}
	return nil, fmt.Errorf("SSE 流结束但未收到匹配响应")
}

func idEqual(raw json.RawMessage, want any) bool {
	if len(raw) == 0 || want == nil {
		return false
	}
	var got any
	if json.Unmarshal(raw, &got) != nil {
		return false
	}
	switch g := got.(type) {
	case float64:
		switch w := want.(type) {
		case int64:
			return int64(g) == w
		case int:
			return int64(g) == int64(w)
		}
	case string:
		return fmt.Sprint(want) == g
	}
	return false
}

func readSnippet(r io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(r, 512))
	s := strings.TrimSpace(strings.ReplaceAll(string(data), "\n", " "))
	if s == "" {
		return "（空响应）"
	}
	return s
}

// normalizeCallResult 把 tools/call 的 content 归一为面板内统一的 ToolResult。
func normalizeCallResult(res callToolResult) *mcp.ToolResult {
	out := &mcp.ToolResult{IsError: res.IsError}
	var texts []string
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			if c.Text != "" {
				texts = append(texts, c.Text)
			}
		case "image":
			if c.Data != "" {
				out.Content = append(out.Content, mcp.Content{Type: "image", Data: c.Data, MimeType: c.MimeType})
			}
		case "resource":
			if c.Resource == nil {
				continue
			}
			if strings.HasPrefix(c.Resource.MIMEType, "image/") && c.Resource.Blob != "" {
				out.Content = append(out.Content, mcp.Content{Type: "image", Data: c.Resource.Blob, MimeType: c.Resource.MIMEType})
				continue
			}
			line := "资源: " + c.Resource.URI
			if c.Resource.Text != "" {
				line += "\n" + c.Resource.Text
			}
			texts = append(texts, line)
		case "resource_link":
			line := "资源链接: " + c.URI
			if c.Name != "" {
				line = "资源链接: " + c.Name + " (" + c.URI + ")"
			}
			texts = append(texts, line)
		case "audio":
			texts = append(texts, "（服务端返回音频内容，面板暂不支持播放）")
		default:
			if c.Text != "" {
				texts = append(texts, c.Text)
			}
		}
	}
	if len(res.StructuredContent) > 0 && string(res.StructuredContent) != "null" {
		var buf bytes.Buffer
		if json.Compact(&buf, res.StructuredContent) == nil {
			texts = append(texts, buf.String())
		}
	}
	if len(texts) > 0 {
		out.Content = append([]mcp.Content{{Type: "text", Text: strings.Join(texts, "\n")}}, out.Content...)
	}
	if len(out.Content) == 0 {
		out.Content = []mcp.Content{{Type: "text", Text: ""}}
	}
	return out
}

// toolSpec 生成描述用的辅助方法。
func (t ToolSpec) DisplayDesc() string {
	d := strings.TrimSpace(t.Description)
	if d == "" {
		d = strings.TrimSpace(t.Title)
	}
	return d
}
