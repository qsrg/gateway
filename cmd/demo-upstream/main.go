// demo-upstream 是冒烟测试用的 MCP Server：提供 echo 和 add 两个工具，
// 通过 Streamable HTTP 提供服务。注册到网关：
//
//	curl -X POST http://127.0.0.1:8080/_admin/mcp-servers \
//	  -H 'X-Register-Token: change-me' \
//	  -d '{"name":"demo1","url":"http://127.0.0.1:19001"}'
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:19001", "listen address")
	tag := flag.String("tag", "", "optional instance tag included in echo response")
	flag.Parse()

	srv := mcp.NewServer(&mcp.Implementation{Name: "demo", Version: "0.1.0"}, nil)

	srv.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "echo the input message",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"message":{"type":"string"}},"required":["message"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ Message string }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + args.Message + *tag}},
		}, nil
	})

	srv.AddTool(&mcp.Tool{
		Name:        "add",
		Description: "add two integers",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},"required":["a","b"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ A, B int }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%d", args.A+args.B)}},
		}, nil
	})

	// JSONResponse: 直接回 application/json，便于 curl 调试。
	// DisableLocalhostProtection: 允许 127.0.0.1 来源请求（本地冒烟）。
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	log.Printf("demo mcp upstream listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, h))
}
