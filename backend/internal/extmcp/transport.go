package extmcp

import (
	"context"
	"fmt"

	"zjpanel/backend/internal/mcp"
)

// RPCClient 统一三种传输（Streamable HTTP / 旧版 SSE / stdio）的最小 MCP 客户端接口。
// headers 仅 HTTP/SSE 使用，stdio 忽略；env 在创建 stdio 时注入。
// 导出给「插件继承 MCP」复用；客户端本身无并发保证，同一会话内调用由实现串行化。
type RPCClient interface {
	ListTools(ctx context.Context, headers map[string]string) ([]ToolSpec, string, error)
	CallTool(ctx context.Context, name string, args map[string]any, headers map[string]string) (*mcp.ToolResult, error)
	Close(ctx context.Context, headers map[string]string)
}

type rpcClient = RPCClient

// NewClient 按明文 Server 配置创建 MCP 客户端（不涉及 SecretBox 解密）。
// 调用方负责先 Validate 配置，并在每次请求时传入 PlainHeaders 组装的头。
func NewClient(s Server, env map[string]string) (RPCClient, error) {
	return newClient(s, env)
}

func newClient(s Server, env map[string]string) (rpcClient, error) {
	switch s.Transport {
	case TransportHTTP:
		return newStreamableClient(s)
	case TransportSSE:
		return newSSEClient(s)
	case TransportStdio:
		return newStdioClient(s, env)
	default:
		return nil, fmt.Errorf("不支持的传输类型: %s", s.Transport)
	}
}
