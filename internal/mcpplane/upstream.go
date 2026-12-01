package mcpplane

import (
	"context"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qsrg/gateway/internal/registry"
)

// UpstreamManager 负责建立网关→上游 MCP Server 的客户端会话。
// MVP 口径：不重试、不 fallback（ADR-0001 Consequences），失败由调用方处理。
type UpstreamManager struct {
	ConnectTimeout time.Duration
	ClientVersion  string
}

type headerRoundTripper struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	return t.base.RoundTrip(req)
}

// Connect 建立一个到上游的会话（含 initialize 握手）。
func (m *UpstreamManager) Connect(ctx context.Context, info registry.ServerInfo) (*mcp.ClientSession, error) {
	rt := http.DefaultTransport
	if len(info.AuthHeaders) > 0 {
		rt = &headerRoundTripper{headers: info.AuthHeaders, base: http.DefaultTransport}
	}
	tr := &mcp.StreamableClientTransport{
		Endpoint:             info.URL,
		HTTPClient:           &http.Client{Transport: rt},
		DisableStandaloneSSE: true, // 不接收服务端主动通知（MVP 只做请求-响应）
		MaxRetries:           -1,   // 不自动重连
	}
	cl := mcp.NewClient(&mcp.Implementation{Name: "gateway", Version: m.ClientVersion}, nil)
	ctx, cancel := context.WithTimeout(ctx, m.ConnectTimeout)
	defer cancel()
	return cl.Connect(ctx, tr, nil)
}

// ListAllTools 用临时会话拉取某上游的全部工具（跟随分页），用于注册时可达性检查。
func (m *UpstreamManager) ListAllTools(ctx context.Context, info registry.ServerInfo, timeout time.Duration) ([]*mcp.Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cs, err := m.Connect(ctx, info)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	return listToolsPaged(ctx, cs)
}

// listToolsPaged 跟随分页拉取一个上游会话的全部工具。
func listToolsPaged(ctx context.Context, cs *mcp.ClientSession) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	cursor := ""
	for page := 0; page < maxListPages; page++ {
		res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		tools = append(tools, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return tools, nil
}
