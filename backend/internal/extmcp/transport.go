package extmcp

import (
	"context"
	"fmt"

	"zjpanel/backend/internal/mcp"
)

// rpcClient 统一三种传输（Streamable HTTP / 旧版 SSE / stdio）的最小 MCP 客户端接口。
// headers 仅 HTTP/SSE 使用，stdio 忽略；env 在创建 stdio 时注入。
type rpcClient interface {
	ListTools(ctx context.Context, headers map[string]string) ([]ToolSpec, string, error)
	CallTool(ctx context.Context, name string, args map[string]any, headers map[string]string) (*mcp.ToolResult, error)
	Close(ctx context.Context, headers map[string]string)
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
