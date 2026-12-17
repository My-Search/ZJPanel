package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// httptest 假 OpenAI 服务：校验请求组装（模型/消息/工具/auth），返回固定 tool_calls 响应。
func TestChatRequestAssemblyAndToolCalls(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"",
			"tool_calls":[{"id":"call_1","type":"function","function":{"name":"panel_info","arguments":"{}"}}]}}]}`))
	}))
	defer srv.Close()

	c := NewClient()
	msgs := []Message{
		{Role: "system", Content: "你是运维助手"},
		{Role: "user", Content: "面板什么状态"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_9", Name: "list_sites", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "call_9", Content: "[]"},
	}
	out, err := c.Chat(context.Background(), Config{
		BaseURL: srv.URL, APIKey: "sk-test", Model: "test-model",
	}, msgs, []Tool{{Name: "panel_info", Description: "面板概览", Schema: map[string]any{"type": "object"}}})
	if err != nil {
		t.Fatalf("Chat 失败: %v", err)
	}

	if gotPath != "/v1/chat/completions" {
		t.Fatalf("端点归一错误: %s", gotPath)
	}
	if gotAuth != "Bearer sk-test" {
		t.Fatalf("鉴权头错误: %s", gotAuth)
	}
	if gotBody.Model != "test-model" || len(gotBody.Messages) != 4 {
		t.Fatalf("请求组装错误: model=%s msgs=%d", gotBody.Model, len(gotBody.Messages))
	}
	if gotBody.Messages[2].ToolCalls[0].Function.Name != "list_sites" {
		t.Fatalf("assistant 工具调用回传丢失")
	}
	if gotBody.Messages[3].ToolCallID != "call_9" {
		t.Fatalf("tool 消息 tool_call_id 丢失")
	}
	if len(gotBody.Tools) != 1 || gotBody.Tools[0].Function.Name != "panel_info" {
		t.Fatalf("工具表组装错误")
	}
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "panel_info" || out.ToolCalls[0].ID != "call_1" {
		t.Fatalf("tool_calls 解析错误: %+v", out.ToolCalls)
	}
}

func TestEndpointNormalization(t *testing.T) {
	cases := map[string]string{
		"https://api.deepseek.com":                  "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/":                 "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/v1":               "https://api.deepseek.com/v1/chat/completions",
		"http://127.0.0.1:11434/v1":                 "http://127.0.0.1:11434/v1/chat/completions",
		"https://open.bigmodel.cn/api/paas/v4":      "https://open.bigmodel.cn/api/paas/v4/chat/completions",
		"https://x.example/api/v1/chat/completions": "https://x.example/api/v1/chat/completions",
	}
	for in, want := range cases {
		if got := endpoint(in); got != want {
			t.Errorf("endpoint(%s) = %s, want %s", in, got, want)
		}
	}
}

// 429 触发一次重试后成功；400 直接失败不重试。
func TestRetryOn429(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
	}))
	defer srv.Close()

	c := NewClient()
	out, err := c.Chat(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil || out.Content != "OK" || n != 2 {
		t.Fatalf("429 重试失败: n=%d out=%+v err=%v", n, out, err)
	}
}

// 400 + 上下文超限关键词 → ErrContextLength 且不盲目重试（仅 1 次请求）。
func TestContextLengthErrorNoRetry(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"This model's maximum context length is 8192 tokens"}}`))
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.Chat(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil)
	if !errors.Is(err, ErrContextLength) {
		t.Fatalf("应归类为 ErrContextLength: %v", err)
	}
	if n != 1 {
		t.Fatalf("上下文超限不应重试，实际请求 %d 次", n)
	}
}

// 413 一定代表请求体超过服务端上限：即使报错没有关键词，也必须按上下文超限处理，
// 否则调用方不会压缩，用户只会反复看到「模型服务返回 413」。
func TestPayloadTooLargeIsContextOverflow(t *testing.T) {
	for _, stream := range []bool{false, true} {
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"error":{"message":"request entity too large"}}`))
		}))
		c := NewClient()
		cfg := Config{BaseURL: srv.URL, Model: "m"}
		var err error
		if stream {
			_, err = c.ChatStream(context.Background(), cfg, []Message{{Role: "user", Content: "hi"}}, nil, nil)
		} else {
			_, err = c.Chat(context.Background(), cfg, []Message{{Role: "user", Content: "hi"}}, nil)
		}
		srv.Close()
		if !errors.Is(err, ErrContextLength) {
			t.Fatalf("stream=%t: 413 应归类为 ErrContextLength: %v", stream, err)
		}
		if n != 1 {
			t.Fatalf("stream=%t: 超限错误不应重试，实际请求 %d 次", stream, n)
		}
	}
}

// 各家网关的「超窗」文案差异很大：识别不到就不会触发压缩，用户只会看到通用报错。
func TestIsContextLengthErrorVariants(t *testing.T) {
	for _, msg := range []string{
		"This model's maximum context length is 128000 tokens",
		"prompt is too long: 210000 tokens > 200000 maximum",
		"Range of input length should be [1, 129024]",
		"Request too large for model m",
		"input is too long",
		"your request exceeded model token limit",
		"上下文长度超过限制",
	} {
		if !isContextLengthError(msg) {
			t.Errorf("应识别为上下文超限: %q", msg)
		}
	}
	for _, msg := range []string{"invalid api key", "rate limit reached", "连接超时"} {
		if isContextLengthError(msg) {
			t.Errorf("不应误判为上下文超限: %q", msg)
		}
	}
}

// 401 非重试错误：只请求一次。
func TestAuthErrorNoRetry(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.Chat(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil)
	if err == nil || strings.Contains(err.Error(), "1") && n != 1 {
		t.Fatalf("401 应只请求一次: n=%d err=%v", n, err)
	}
}

// 流式空闲看门狗：对端吐一段推理后静默挂死（不再有字节），应在空闲上限内主动断开，
// 返回 ErrStreamIdle 且把已流出的增量推给回调（调用方可定稿半截内容后自愈重试）。
func TestChatStreamIdleTimeout(t *testing.T) {
	old := streamIdleTimeout
	streamIdleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { streamIdleTimeout = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"半截思考\"}}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 挂死：直到客户端看门狗取消请求；硬超时兜底，保证 srv.Close() 不被 handler 卡死
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c := NewClient()
	var deltas []string
	msg, err := c.ChatStream(ctx, Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil,
		func(d StreamDelta) error { deltas = append(deltas, d.Text); return nil })
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("应归类为 ErrStreamIdle: %v", err)
	}
	if len(deltas) != 1 || deltas[0] != "半截思考" {
		t.Fatalf("挂死前流出的增量应已推送: %v", deltas)
	}
	_ = msg // 部分结果（reasoning 不回流，仅正文累积）
}

// 空闲看门狗覆盖响应头等待期：对端连响应头都不发（连接挂死），同样应在上限内断开。
func TestChatStreamIdleTimeoutBeforeHeaders(t *testing.T) {
	old := streamIdleTimeout
	streamIdleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { streamIdleTimeout = old })
	oldFirst := streamFirstByteTimeout
	streamFirstByteTimeout = 300 * time.Millisecond
	t.Cleanup(func() { streamFirstByteTimeout = oldFirst })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 连响应头都不写，直接挂死；硬超时兜底，保证 srv.Close() 不被 handler 卡死
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c := NewClient()
	_, err := c.ChatStream(ctx, Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil, nil)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("响应头阶段挂死也应归类为 ErrStreamIdle: %v", err)
	}
}

// 网关以 HTTP 200 + SSE error 事件报上游故障（如 mag 的 api_error code=503）时，
// 必须按可重试错误在流式通道内退避重试，而不是降级非流式（非流式 120s 硬超时会吞掉真实错误）。
func TestChatStreamSSEErrorRetries(t *testing.T) {
	streamReq, nonStreamReq := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body chatRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !body.Stream {
			nonStreamReq++
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"fallback"}}]}`))
			return
		}
		streamReq++
		w.Header().Set("Content-Type", "text/event-stream")
		if streamReq == 1 {
			fmt.Fprint(w, "event: error\ndata: {\"error\":{\"message\":\"所有渠道均失败\",\"type\":\"api_error\",\"code\":503}}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	c := NewClient()
	out, err := c.ChatStream(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil || out.Content != "OK" {
		t.Fatalf("SSE error 事件应重试后成功: out=%+v err=%v", out, err)
	}
	if streamReq != 2 || nonStreamReq != 0 {
		t.Fatalf("应只在流式通道重试: stream=%d nonStream=%d", streamReq, nonStreamReq)
	}
}

// 流内 error 事件命中上下文超限关键词 → ErrContextLength 且不重试（交给调用方折半压缩）。
func TestChatStreamSSEContextLengthError(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: error\ndata: {\"error\":{\"message\":\"This model's maximum context length is 8192 tokens\",\"type\":\"api_error\",\"code\":503}}\n\n")
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.ChatStream(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil, nil)
	if !errors.Is(err, ErrContextLength) {
		t.Fatalf("流内上下文超限应归类为 ErrContextLength: %v", err)
	}
	if n != 1 {
		t.Fatalf("上下文超限不应重试，实际请求 %d 次", n)
	}
}

// 不可重试的流内 error 事件（请求参数错误）只请求一次，原样返回错误。
func TestChatStreamSSEErrorNonRetryable(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: error\ndata: {\"error\":{\"message\":\"invalid parameter\",\"type\":\"invalid_request_error\",\"code\":400}}\n\n")
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.ChatStream(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid parameter") {
		t.Fatalf("应返回模型服务错误: %v", err)
	}
	if n != 1 {
		t.Fatalf("invalid_request_error 不应重试，实际请求 %d 次", n)
	}
}

// 4xx 不再降级为非流式 Chat：只发一次请求并返回 HTTP 状态错误。
func TestChatStream4xxNoNonStreamFallback(t *testing.T) {
	streamReq, nonStreamReq := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body chatRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !body.Stream {
			nonStreamReq++
		} else {
			streamReq++
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid parameter","type":"invalid_request_error"}}`))
	}))
	defer srv.Close()

	c := NewClient()
	_, err := c.ChatStream(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("应返回模型服务 400: %v", err)
	}
	if streamReq != 1 || nonStreamReq != 0 {
		t.Fatalf("4xx 不应降级非流式: stream=%d nonStream=%d", streamReq, nonStreamReq)
	}
}

// 网关无视 stream 参数、直接回完整 JSON 时，就地解析（不再另发一次非流式请求）。
func TestChatStreamParsesPlainJSONResponse(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"完整回答"}}]}`))
	}))
	defer srv.Close()

	var deltas []string
	c := NewClient()
	out, err := c.ChatStream(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil,
		func(d StreamDelta) error { deltas = append(deltas, d.Text); return nil })
	if err != nil || out.Content != "完整回答" {
		t.Fatalf("纯 JSON 响应应就地解析: out=%+v err=%v", out, err)
	}
	if n != 1 {
		t.Fatalf("不应另发一次非流式请求: n=%d", n)
	}
	if len(deltas) != 1 || deltas[0] != "完整回答" {
		t.Fatalf("应一次性推送完整内容: %v", deltas)
	}
}

// reasoning_effort 透传：非空时作为顶层字段发送，空串时不出现（部分网关对空串会 400）。
func TestChatSendsReasoningEffort(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()

	c := NewClient()
	if _, err := c.Chat(context.Background(), Config{BaseURL: srv.URL, Model: "m", ReasoningEffort: "high"},
		[]Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Chat 失败: %v", err)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort 未发送: %v", body["reasoning_effort"])
	}

	body = nil
	if _, err := c.Chat(context.Background(), Config{BaseURL: srv.URL, Model: "m"},
		[]Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatalf("Chat 失败: %v", err)
	}
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("空思考强度不应发送该字段: %v", body["reasoning_effort"])
	}
}
