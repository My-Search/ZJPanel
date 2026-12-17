package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// OpenAI 兼容 chat completions 客户端（手写最小实现，与 internal/mcp 的手写哲学一致）。
// DeepSeek / Qwen / GLM / Kimi / OpenRouter / one-api / Ollama 等均兼容该协议；
// 非流式调用：一轮一响应；流式调用（ChatStream）：SSE 增量回调，正文/思考过程逐段推送。

// Config 模型接入配置（APIKey 由调用方解密后传入，本包不落盘）。
type Config struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
	Model   string `json:"model"`
	// ReasoningEffort 思考强度（OpenAI 兼容的 reasoning_effort，如 minimal/low/medium/high）。
	// 空串不发送该字段，由服务端/模型决定默认；由调用方按会话选择传入。
	ReasoningEffort string `json:"-"`
}

// Check 配置完整性校验。
func (c Config) Check() error {
	if strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.Model) == "" {
		return fmt.Errorf("请先在设置中配置模型（BaseURL 与模型名必填）")
	}
	return nil
}

// Tool function calling 的工具定义（Schema 即 JSON Schema，直接来自 MCP 注册表）。
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema"`
}

// ToolCall 模型发起的一次工具调用请求。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON 字符串（原样透传）
}

// Part 多模态消息片段：text 或 image_url（OpenAI vision 兼容格式）。
// ImageURL 可以是 data:image/...;base64,...，也可以是 http(s) URL；
// Width/Height 只用于本地 token 估算，不进入 wire 请求。
type Part struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"imageUrl,omitempty"`
	Width    int    `json:"-"`
	Height   int    `json:"-"`
}

// Message 对话消息。Role: system | user | assistant | tool；
// assistant 消息可携带 ToolCalls；tool 消息用 ToolCallID 对应被调用的工具。
// Parts 非空时按 OpenAI 多模态 content 数组发送（Content 会作为首个 text 片段）。
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Parts      []Part     `json:"parts,omitempty"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	ToolCallID string     `json:"toolCallId,omitempty"`
	Usage      Usage      `json:"usage,omitempty"`
}

// Usage 模型返回的 token 用量（部分网关不返回，缺失时为 0）。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ---- wire 格式（OpenAI 协议字段） ----

type wireFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function wireFunc `json:"function"`
}

type wireImageURL struct {
	URL string `json:"url"`
}

type wireContent struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *wireImageURL `json:"image_url,omitempty"`
}

type wireMsg struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

// contentForWire 单条消息转为 OpenAI content：纯文本用 string，带图片时用片段数组。
func contentForWire(m Message) any {
	if len(m.Parts) == 0 {
		return m.Content
	}
	parts := make([]wireContent, 0, len(m.Parts)+1)
	if strings.TrimSpace(m.Content) != "" {
		parts = append(parts, wireContent{Type: "text", Text: m.Content})
	}
	for _, p := range m.Parts {
		switch p.Type {
		case "image_url":
			if p.ImageURL != "" {
				parts = append(parts, wireContent{Type: "image_url", ImageURL: &wireImageURL{URL: p.ImageURL}})
			}
		default:
			if p.Text != "" {
				parts = append(parts, wireContent{Type: "text", Text: p.Text})
			}
		}
	}
	return parts
}

type wireToolDef struct {
	Type     string       `json:"type"`
	Function wireToolFunc `json:"function"`
}

type wireToolFunc struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []wireMsg     `json:"messages"`
	Tools       []wireToolDef `json:"tools,omitempty"`
	Temperature float64       `json:"temperature"`
	Stream      bool          `json:"stream,omitempty"`
	// ReasoningEffort OpenAI 兼容的思考强度字段：不填不发送（部分网关对空串/未知值会 400）。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Role      string         `json:"role"`
			Content   string         `json:"content"`
			ToolCalls []wireToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage     `json:"usage"`
	Error *wireError `json:"error"`
}

// ---- 流式 wire 格式（SSE data 块） ----

type wireToolCallDelta struct {
	Index    int      `json:"index"`
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function wireFunc `json:"function"`
}

// wireError OpenAI 错误对象。code 可能是数字（503）也可能是字符串（rate_limit_exceeded），用 any 接。
type wireError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content   string              `json:"content"`
			Reasoning string              `json:"reasoning_content"` // GLM/DeepSeek 等思考模型
			ToolCalls []wireToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage     `json:"usage"`
	Error *wireError `json:"error"`
}

// errorStatusCode 从错误对象的 code 字段（数字或数字字符串）取状态码。
func errorStatusCode(v any) (int, bool) {
	switch c := v.(type) {
	case float64:
		return int(c), true
	case int:
		return c, true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(c)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// streamErrorRetryable 判断 SSE error 事件是否值得重试：HTTP 200 之后才出现的错误事件
// 大多来自上游失败/路由耗尽/限流（网关通常把这类失败包成 api_error，code=503）；
// 只有明确的请求参数/鉴权类错误不可重试。上下文超限由调用处单独归类。
func streamErrorRetryable(e *wireError) bool {
	if code, ok := errorStatusCode(e.Code); ok {
		if code == http.StatusTooManyRequests || code >= 500 {
			return true
		}
		if code >= 400 && code < 500 {
			return false
		}
	}
	switch strings.ToLower(strings.TrimSpace(e.Type)) {
	case "invalid_request_error", "authentication_error", "permission_error", "not_found_error":
		return false
	}
	return true
}

// Client OpenAI 兼容客户端。
type Client struct {
	http       *http.Client // 非流式：整体 120s 超时
	streamHTTP *http.Client // 流式：不限整体时长，生命周期由 ctx 控制
}

func NewClient() *Client {
	return &Client{
		http:       &http.Client{Timeout: 120 * time.Second},
		streamHTTP: &http.Client{},
	}
}

// ErrContextLength 上下文超限：调用方应压缩上下文后重试（可用 errors.Is 判定）。
var ErrContextLength = errors.New("上下文超限")

// ErrStreamIdle 流式响应空闲超时：连接静默挂死（网关半开/服务端生成挂住），流上长时间没有任何字节。
// 不在本层重试/降级，原样返回给调用方——调用方可定稿已流出的半截内容后立即重试（runner 自愈）。
var ErrStreamIdle = errors.New("流式响应空闲超时")

// streamIdleTimeout 流式请求的"已开始输出后"空闲上限：超过该时长没有任何字节（含响应头等待期）即判定连接挂死，
// 主动断开。流式客户端不带整体超时（长思考/长工具生成合法），只能靠空闲判活；
// 没有它，半开连接会让 sc.Scan() 永久阻塞，而会话 ctx 只在手动停止时才取消 → 运行卡死。
var (
	streamIdleTimeout      = 180 * time.Second
	streamFirstByteTimeout = 10 * time.Minute // 大上下文慢模型的首字节等待，远长于流中停顿
)

// SetStreamIdleTimeout 调整流式空闲上限（<=0 忽略）。供测试缩短周期用，正常运行用默认 180s。
func SetStreamIdleTimeout(d time.Duration) {
	if d > 0 {
		streamIdleTimeout = d
	}
}

// SetStreamFirstByteTimeout 调整首字节等待上限（<=0 忽略）。供测试缩短周期用。
func SetStreamFirstByteTimeout(d time.Duration) {
	if d > 0 {
		streamFirstByteTimeout = d
	}
}

// isContextLengthError 按各厂商报错关键词识别上下文超限（OpenAI/DeepSeek/Qwen/GLM/Ollama 等）。
func isContextLengthError(msg string) bool {
	m := strings.ToLower(msg)
	for _, kw := range []string{
		"context length", "context_length", "context limit", "context window",
		"maximum context", "maximum prompt length", "exceeds the maximum",
		"too many tokens", "too many input tokens", "token limit", "reduce the length",
		"prompt is too long", "input is too long", "input length", "request too large", "payload too large",
		"上下文长度", "超上下文", "上下文超限", "输入超限", "输入过长", "请求过大", "长度超出",
	} {
		if strings.Contains(m, kw) {
			return true
		}
	}
	return false
}

// endpoint 归一：已带版本段（/v1、/v4 等，如 GLM 的 /api/paas/v4）或以 /api 结尾时
// 原样追加 /chat/completions；否则补 /v1（DeepSeek/Qwen 等官方地址的常规写法）。
var versionSuffix = regexp.MustCompile(`(/v[0-9]+[a-z]*|/api)$`)

func endpoint(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return base
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if versionSuffix.MatchString(base) {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

// Chat 单轮对话调用：发送全部消息与工具表，返回助手的下一条消息（可能带工具调用）。
//
// 重试策略：最多重试 MaxRetries 次（429/5xx/网络错误），指数退避（2s 起、30s 封顶，
// 带抖动——不连续轰炸）；401/404 等客户端错误直接失败不浪费重试。
// 上下文超限错误（ErrContextLength）原样返回给调用方，由其压缩后重试，不在本层盲目重试。
func (c *Client) Chat(ctx context.Context, cfg Config, msgs []Message, tools []Tool) (Message, error) {
	if err := cfg.Check(); err != nil {
		return Message{}, err
	}
	req := chatRequest{Model: cfg.Model, Temperature: 0.3, ReasoningEffort: cfg.ReasoningEffort}
	for _, m := range msgs {
		wm := wireMsg{Role: m.Role, Content: contentForWire(m), ToolCallID: m.ToolCallID}
		for _, tc := range m.ToolCalls {
			wm.ToolCalls = append(wm.ToolCalls, wireToolCall{
				ID: tc.ID, Type: "function", Function: wireFunc{Name: tc.Name, Arguments: tc.Arguments},
			})
		}
		req.Messages = append(req.Messages, wm)
	}
	for _, t := range tools {
		req.Tools = append(req.Tools, wireToolDef{Type: "function", Function: wireToolFunc{
			Name: t.Name, Description: t.Description, Parameters: t.Schema,
		}})
	}

	const maxRetries = 10
	retryWindow := 10 * time.Minute
	started := time.Now()
	backoff := 2 * time.Second
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			if time.Since(started) > retryWindow {
				return Message{}, lastErr
			}
			// 指数退避 + 抖动：不连续重试，且随时响应停止/取消
			delay := backoff + time.Duration(rand.Int63n(int64(backoff/4+time.Second)))
			if backoff < 30*time.Second {
				backoff *= 2
			}
			select {
			case <-ctx.Done():
				return Message{}, ctx.Err()
			case <-time.After(delay):
			}
		}
		msg, retryable, err := c.callOnce(ctx, cfg, req)
		if err == nil {
			return msg, nil
		}
		lastErr = err
		if !retryable {
			return Message{}, err
		}
	}
	return Message{}, lastErr
}

func (c *Client) callOnce(ctx context.Context, cfg Config, req chatRequest) (Message, bool, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Message{}, false, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint(cfg.BaseURL), bytes.NewReader(body))
	if err != nil {
		return Message{}, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return Message{}, false, fmt.Errorf("请求模型服务失败: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return Message{}, false, fmt.Errorf("读取模型响应失败: %w", err)
	}
	var cr chatResponse
	_ = json.Unmarshal(data, &cr)
	if resp.StatusCode >= 400 {
		msg := ""
		if cr.Error != nil {
			msg = cr.Error.Message
		}
		if msg == "" {
			msg = strings.TrimSpace(string(data))
			if len(msg) > 300 {
				msg = msg[:300]
			}
		}
		// 上下文超限：不同厂商报错措辞不一，按关键词识别（400）。
		// 413 无条件视为请求体过大（已超服务端/模型上限），必须压缩后重试。
		// 不做普通重试——调用方应压缩上下文后重试。
		if resp.StatusCode == http.StatusRequestEntityTooLarge ||
			(resp.StatusCode == http.StatusBadRequest && isContextLengthError(msg)) {
			return Message{}, false, fmt.Errorf("%w: %s", ErrContextLength, msg)
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return Message{}, retryable, fmt.Errorf("模型服务返回 %d: %s", resp.StatusCode, msg)
	}
	if cr.Error != nil {
		return Message{}, false, fmt.Errorf("模型服务错误: %s", cr.Error.Message)
	}
	if len(cr.Choices) == 0 {
		return Message{}, false, fmt.Errorf("模型返回空响应")
	}
	m := cr.Choices[0].Message
	out := Message{Role: "assistant", Content: m.Content}
	if cr.Usage != nil {
		out.Usage = *cr.Usage
	}
	for _, tc := range m.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}
	if out.Content == "" && len(out.ToolCalls) == 0 {
		return Message{}, false, fmt.Errorf("模型返回空响应")
	}
	return out, false, nil
}

// Ping 连通性测试：发一句固定问候，能返回任意内容即视为配置可用。
func (c *Client) Ping(ctx context.Context, cfg Config) error {
	_, err := c.Chat(ctx, cfg, []Message{{Role: "user", Content: "回复“OK”两个字母即可"}}, nil)
	return err
}

// ===================== 流式调用 =====================

// StreamDelta 流式增量：Kind 为 "content"（正文）或 "reasoning"（思考过程）。
type StreamDelta struct {
	Kind string
	Text string
}

// ChatStream 流式单轮对话：语义与 Chat 一致，但正文/思考过程按增量经 onDelta 回调推送，
// 工具调用仍在结束时一次性返回（流式中按 index 碎片累积）。
//
// 重试策略与 Chat 相同（429/5xx/网络错误/流内 api_error 事件指数退避），但仅在收到任何增量之前才允许重试——
// 已向调用方推送过内容后中断的，返回已累积的 Message 与错误，由调用方决定如何收尾。
// 4xx / 流内错误不再另发一次非流式 Chat 兜底：非流式客户端有 120s 整体硬超时，
// 大上下文摘要（十几万 token 的新 prompt）会被它直接判死，还会吞掉原始错误掩盖真实原因。
// 网关无视 stream 直接回完整 JSON 时，就地按非流式响应解析。
// onDelta 返回 error 时立即中止并原样返回该错误。
func (c *Client) ChatStream(ctx context.Context, cfg Config, msgs []Message, tools []Tool, onDelta func(StreamDelta) error) (Message, error) {
	if err := cfg.Check(); err != nil {
		return Message{}, err
	}
	req := chatRequest{Model: cfg.Model, Temperature: 0.3, Stream: true, ReasoningEffort: cfg.ReasoningEffort}
	for _, m := range msgs {
		wm := wireMsg{Role: m.Role, Content: contentForWire(m), ToolCallID: m.ToolCallID}
		for _, tc := range m.ToolCalls {
			wm.ToolCalls = append(wm.ToolCalls, wireToolCall{
				ID: tc.ID, Type: "function", Function: wireFunc{Name: tc.Name, Arguments: tc.Arguments},
			})
		}
		req.Messages = append(req.Messages, wm)
	}
	for _, t := range tools {
		req.Tools = append(req.Tools, wireToolDef{Type: "function", Function: wireToolFunc{
			Name: t.Name, Description: t.Description, Parameters: t.Schema,
		}})
	}

	const maxRetries = 10
	retryWindow := 10 * time.Minute
	started := time.Now()
	backoff := 2 * time.Second
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			if time.Since(started) > retryWindow {
				return Message{}, lastErr
			}
			delay := backoff + time.Duration(rand.Int63n(int64(backoff/4+time.Second)))
			if backoff < 30*time.Second {
				backoff *= 2
			}
			select {
			case <-ctx.Done():
				return Message{}, ctx.Err()
			case <-time.After(delay):
			}
		}
		msg, emitted, retryable, err := c.callOnceStream(ctx, cfg, req, onDelta)
		if err == nil {
			return msg, nil
		}
		if errors.Is(err, ErrStreamIdle) {
			// 空闲挂死不在本层重试也不降级非流式（大概率同样挂死），交调用方自愈
			return msg, err
		}
		if emitted {
			// 已推送过增量：不可重试（重放会重复输出），交调用方收尾
			return msg, err
		}
		lastErr = err
		if ctx.Err() != nil {
			return Message{}, ctx.Err()
		}
		// 上下文超限：降级非流式也只会同样超限，直接交给调用方压缩，
		// 别再白白多发一次大请求。
		if errors.Is(err, ErrContextLength) {
			return Message{}, err
		}
		if !retryable {
			// 4xx 等非重试错误原样返回，不再降级非流式兜底（避免 120s 硬超时吞掉真实错误）
			return Message{}, err
		}
	}
	return Message{}, lastErr
}

// callOnceStream 发起一次流式请求并消费 SSE。
// 返回 emitted 标记是否已向 onDelta 推送过内容；出错时携带已累积的部分结果。
// 带空闲看门狗：整条链路（含响应头等待、SSE 读取）超过 streamIdleTimeout 没有任何字节
// 就主动断开并返回 ErrStreamIdle——流式客户端无整体超时，没有看门狗时半开连接会永久阻塞读取。
func (c *Client) callOnceStream(ctx context.Context, cfg Config, req chatRequest, onDelta func(StreamDelta) error) (Message, bool, bool, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Message{}, false, false, err
	}
	// 可独立取消的请求 ctx：看门狗只杀这次请求，不影响会话级 ctx
	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint(cfg.BaseURL), bytes.NewReader(body))
	if err != nil {
		return Message{}, false, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	// 空闲看门狗：最近一次收到字节的时间戳，静默超过上限即取消请求（覆盖连接/响应头/SSE 全程）。
	// 首字节前用更长的等待窗（大上下文预填充可能很慢），收到首字节后按流中空闲上限判活。
	var lastActive int64 = time.Now().UnixNano()
	var idleFired atomic.Bool
	var gotFirstByte atomic.Bool
	touch := func() {
		gotFirstByte.Store(true)
		atomic.StoreInt64(&lastActive, time.Now().UnixNano())
	}
	idleLimit := func() time.Duration {
		if gotFirstByte.Load() {
			return streamIdleTimeout
		}
		return streamFirstByteTimeout
	}
	go func() {
		// 检查间隔 = 上限的 1/4（下限 50ms，方便测试把上限调小）
		interval := streamIdleTimeout / 4
		if interval < 50*time.Millisecond {
			interval = 50 * time.Millisecond
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-reqCtx.Done():
				return
			case <-ticker.C:
				last := time.Unix(0, atomic.LoadInt64(&lastActive))
				if time.Since(last) > idleLimit() {
					idleFired.Store(true)
					cancelReq()
					return
				}
			}
		}
	}()
	resp, err := c.streamHTTP.Do(httpReq)
	if err != nil {
		if idleFired.Load() {
			return Message{}, false, false, fmt.Errorf("%w（等待首字节超过 %v）", ErrStreamIdle, streamFirstByteTimeout)
		}
		return Message{}, false, true, fmt.Errorf("请求模型服务失败: %w", err)
	}
	defer resp.Body.Close()

	out := Message{Role: "assistant"}
	emitted := false
	emit := func(kind, text string) error {
		if text == "" || onDelta == nil {
			return nil
		}
		emitted = true
		return onDelta(StreamDelta{Kind: kind, Text: text})
	}

	if resp.StatusCode >= 400 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		var cr chatResponse
		_ = json.Unmarshal(data, &cr)
		msg := ""
		if cr.Error != nil {
			msg = cr.Error.Message
		}
		if msg == "" {
			msg = strings.TrimSpace(string(data))
			if len(msg) > 300 {
				msg = msg[:300]
			}
		}
		// 413 无条件视为请求体过大；400 按关键词识别（各厂商措辞不一）。
		if resp.StatusCode == http.StatusRequestEntityTooLarge ||
			(resp.StatusCode == http.StatusBadRequest && isContextLengthError(msg)) {
			return Message{}, false, false, fmt.Errorf("%w: %s", ErrContextLength, msg)
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return Message{}, false, retryable, fmt.Errorf("模型服务返回 %d: %s", resp.StatusCode, msg)
	}

	// 部分网关无视 stream 参数，直接回完整 JSON 响应（Content-Type: application/json）。
	// 就地按非流式响应解析，不再另发一次非流式请求（非流式客户端 120s 硬超时会吞掉真实错误）。
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); !strings.Contains(ct, "event-stream") {
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if rerr != nil {
			return Message{}, false, true, fmt.Errorf("读取模型响应失败: %w", rerr)
		}
		var cr chatResponse
		_ = json.Unmarshal(data, &cr)
		if cr.Error != nil {
			if isContextLengthError(cr.Error.Message) {
				return Message{}, false, false, fmt.Errorf("%w: %s", ErrContextLength, cr.Error.Message)
			}
			return Message{}, false, streamErrorRetryable(cr.Error), fmt.Errorf("模型服务错误: %s", cr.Error.Message)
		}
		if len(cr.Choices) == 0 {
			return Message{}, false, false, fmt.Errorf("模型返回空响应")
		}
		m := cr.Choices[0].Message
		jm := Message{Role: "assistant", Content: m.Content}
		if cr.Usage != nil {
			jm.Usage = *cr.Usage
		}
		for _, tc := range m.ToolCalls {
			jm.ToolCalls = append(jm.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
		if jm.Content == "" && len(jm.ToolCalls) == 0 {
			return Message{}, false, false, fmt.Errorf("模型返回空响应")
		}
		if jm.Content != "" {
			if err := emit("content", jm.Content); err != nil {
				return jm, false, false, err
			}
		}
		return jm, false, false, nil
	}

	// 逐行消费 SSE：data: {...} / data: [DONE]
	calls := map[int]*ToolCall{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		touch() // 任何字节流动都算存活
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk streamChunk
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		if chunk.Error != nil {
			msg := chunk.Error.Message
			// 网关以 200 SSE 的 error 事件回传上游超限时，必须按上下文超限归类，才能触发压缩/折半重试
			if isContextLengthError(msg) {
				return Message{}, false, false, fmt.Errorf("%w: %s", ErrContextLength, msg)
			}
			return out, emitted, streamErrorRetryable(chunk.Error), fmt.Errorf("模型服务错误: %s", msg)
		}
		if chunk.Usage != nil {
			out.Usage = *chunk.Usage
		}
		for _, ch := range chunk.Choices {
			d := ch.Delta
			if d.Reasoning != "" {
				if err := emit("reasoning", d.Reasoning); err != nil {
					return out, emitted, false, err
				}
			}
			if d.Content != "" {
				out.Content += d.Content
				if err := emit("content", d.Content); err != nil {
					return out, emitted, false, err
				}
			}
			for _, tcd := range d.ToolCalls {
				tc := calls[tcd.Index]
				if tc == nil {
					tc = &ToolCall{}
					calls[tcd.Index] = tc
				}
				if tcd.ID != "" {
					tc.ID = tcd.ID
				}
				if tcd.Function.Name != "" {
					tc.Name = tcd.Function.Name
				}
				tc.Arguments += tcd.Function.Arguments
			}
		}
	}
	if err := sc.Err(); err != nil {
		if idleFired.Load() {
			// 看门狗触发：连接静默挂死被主动断开。已累积内容随错误返回（emitted 由调用方定稿），不重试
			return out, emitted, false, fmt.Errorf("%w（超过 %v 没有收到任何数据）", ErrStreamIdle, idleLimit())
		}
		// 网络中断/ctx 取消：已累积内容随结果返回（emitted 决定是否可重试）
		return out, emitted, true, fmt.Errorf("读取模型流式响应失败: %w", err)
	}
	for i := 0; i < len(calls); i++ {
		if tc := calls[i]; tc != nil && tc.Name != "" {
			out.ToolCalls = append(out.ToolCalls, *tc)
		}
	}
	if out.Content == "" && len(out.ToolCalls) == 0 {
		return Message{}, emitted, false, fmt.Errorf("模型返回空响应")
	}
	return out, emitted, false, nil
}
