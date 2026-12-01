package mcpplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qsrg/gateway/internal/registry"
)

// startUpstream 起一个真实的 Streamable HTTP MCP 假上游，echo 工具返回 echoPrefix+message。
func startUpstream(t *testing.T, name, echoPrefix string) registry.ServerInfo {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: name, Version: "test"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "echo the input message",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"message":{"type":"string"}},"required":["message"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ Message string }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: echoPrefix + args.Message}}}, nil
	})
	srv.AddTool(&mcp.Tool{
		Name:        "unique_" + name,
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name}}}, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return registry.ServerInfo{Name: name, InstanceID: name + "-1", URL: ts.URL}
}

func newTestPlane(t *testing.T) (*Plane, *registry.Memory, *UpstreamManager) {
	t.Helper()
	reg := registry.NewMemory()
	mgr := &UpstreamManager{ConnectTimeout: 500 * time.Millisecond, ClientVersion: "test"}
	p := &Plane{
		Reg:              reg,
		Mgr:              mgr,
		Store:            NewSessionStore(),
		Version:          "test",
		MaxBody:          1 << 20,
		ToolsListTimeout: 2 * time.Second,
		ToolsCallTimeout: 5 * time.Second,
	}
	return p, reg, mgr
}

// callRPC 对 Plane 发一次 JSON-RPC POST，返回 HTTP 状态、响应头和响应体（已解析的 map）。
func callRPC(t *testing.T, p *Plane, scope, session string, method string, params any) (int, http.Header, map[string]any) {
	t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	rec := httptest.NewRecorder()
	p.ServePost(rec, req, scope)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, rec.Header(), out
}

func toolNames(t *testing.T, resp map[string]any) []string {
	t.Helper()
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		return nil
	}
	var names []string
	if tools, ok := result["tools"].([]any); ok {
		for _, tm := range tools {
			if m, ok := tm.(map[string]any); ok {
				names = append(names, fmt.Sprint(m["name"]))
			}
		}
	}
	return names
}

func textOf(t *testing.T, resp map[string]any) string {
	t.Helper()
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		return ""
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	c0, _ := content[0].(map[string]any)
	return fmt.Sprint(c0["text"])
}

func TestAggregateFlow(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	alpha := startUpstream(t, "alpha", "alpha-echo: ")
	beta := startUpstream(t, "beta", "beta-echo: ")
	_ = reg.Register(context.Background(), alpha)
	_ = reg.Register(context.Background(), beta)

	// initialize
	code, hdr, resp := callRPC(t, p, "", "", "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test-agent", "version": "0"},
	})
	if code != 200 {
		t.Fatalf("initialize: http %d, body %v", code, resp)
	}
	sid := hdr.Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("initialize: missing Mcp-Session-Id header")
	}
	if pv, _ := resp["result"].(map[string]any)["protocolVersion"]; pv != "2025-06-18" {
		t.Fatalf("protocolVersion = %v, want echoed 2025-06-18", pv)
	}

	// notification → 202
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mcp-Session-Id", sid)
	rec := httptest.NewRecorder()
	p.ServePost(rec, req, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("notification: http %d, want 202", rec.Code)
	}

	// ping
	code, _, resp = callRPC(t, p, "", sid, "ping", nil)
	if code != 200 {
		t.Fatalf("ping: http %d", code)
	}

	// tools/list：合并 + 命名空间前缀
	_, _, resp = callRPC(t, p, "", sid, "tools/list", nil)
	names := toolNames(t, resp)
	want := []string{"alpha__echo", "alpha__unique_alpha", "beta__echo", "beta__unique_beta"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("tools/list = %v, want %v", names, want)
	}

	// tools/call 跨两个 server 路由
	_, _, resp = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "hi"}})
	if got := textOf(t, resp); got != "alpha-echo: hi" {
		t.Fatalf("alpha__echo = %q, want %q", got, "alpha-echo: hi")
	}
	_, _, resp = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "beta__echo", "arguments": map[string]any{"message": "yo"}})
	if got := textOf(t, resp); got != "beta-echo: yo" {
		t.Fatalf("beta__echo = %q, want %q", got, "beta-echo: yo")
	}

	// 未知工具 → 网关错误码
	_, _, resp = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "nope__echo"})
	if e, _ := resp["error"].(map[string]any); e == nil || int(e["code"].(float64)) != errCodeGateway {
		t.Fatalf("unknown tool: resp %v", resp)
	}

	// 未初始化的会话 → 404
	code, _, _ = callRPC(t, p, "", "bogus-session", "tools/list", nil)
	if code != http.StatusNotFound {
		t.Fatalf("bogus session: http %d, want 404", code)
	}

	// DELETE 会话
	req = httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	req.Header.Set("Mcp-Session-Id", sid)
	rec = httptest.NewRecorder()
	p.ServeDelete(rec, req, "")
	if rec.Code != 200 {
		t.Fatalf("delete session: http %d", rec.Code)
	}
	code, _, _ = callRPC(t, p, "", sid, "tools/list", nil)
	if code != http.StatusNotFound {
		t.Fatalf("after delete: http %d, want 404", code)
	}
}

func TestDirectFlow(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	alpha := startUpstream(t, "alpha", "alpha-echo: ")
	_ = reg.Register(context.Background(), alpha)

	code, hdr, resp := callRPC(t, p, "alpha", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != 200 {
		t.Fatalf("initialize: http %d, body %v", code, resp)
	}
	sid := hdr.Get("Mcp-Session-Id")

	// 直连端点：工具无前缀
	_, _, resp = callRPC(t, p, "alpha", sid, "tools/list", nil)
	names := toolNames(t, resp)
	want := []string{"echo", "unique_alpha"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("direct tools/list = %v, want %v", names, want)
	}
	_, _, resp = callRPC(t, p, "alpha", sid, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"message": "hi"}})
	if got := textOf(t, resp); got != "alpha-echo: hi" {
		t.Fatalf("direct echo = %q", got)
	}

	// 聚合会话在直连端点不可用（作用域隔离）
	_, aggHdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	code, _, _ = callRPC(t, p, "alpha", aggHdr.Get("Mcp-Session-Id"), "tools/list", nil)
	if code != http.StatusNotFound {
		t.Fatalf("aggregate session on direct endpoint: http %d, want 404", code)
	}

	// 未注册的 server
	code, _, resp = callRPC(t, p, "ghost", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != 200 {
		t.Fatalf("ghost initialize should still succeed (lazy), http %d", code)
	}
	_, ghostHdr, _ := callRPC(t, p, "ghost", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	code, _, resp = callRPC(t, p, "ghost", ghostHdr.Get("Mcp-Session-Id"), "tools/list", nil)
	if e, _ := resp["error"].(map[string]any); e == nil || int(e["code"].(float64)) != errCodeGateway {
		t.Fatalf("ghost tools/list: resp %v", resp)
	}
}

func TestProtocolEdgeCases(t *testing.T) {
	p, _, _ := newTestPlane(t)

	// 批量数组 → 解析错误
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader([]byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	p.ServePost(rec, req, "")
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if e, _ := resp["error"].(map[string]any); e == nil || int(e["code"].(float64)) != -32700 {
		t.Fatalf("batch: resp %v", resp)
	}

	// 不支持的协议版本 → 回退到最新
	_, hdr, resp := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "1999-01-01"})
	if pv, _ := resp["result"].(map[string]any)["protocolVersion"]; pv != latestProtocolVersion {
		t.Fatalf("fallback protocolVersion = %v, want %v", pv, latestProtocolVersion)
	}

	// 未知方法 → -32601
	_, _, resp = callRPC(t, p, "", hdr.Get("Mcp-Session-Id"), "resources/list", nil)
	if e, _ := resp["error"].(map[string]any); e == nil || int(e["code"].(float64)) != -32601 {
		t.Fatalf("unknown method: resp %v", resp)
	}

	// 错误的 Content-Type → 415
	req = httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	p.ServePost(rec, req, "")
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain: http %d, want 415", rec.Code)
	}
}

func TestToolsListUnreachableServerSkipped(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	alive := startUpstream(t, "alive", "alive: ")
	_ = reg.Register(context.Background(), alive)
	_ = reg.Register(context.Background(), registry.ServerInfo{Name: "dead", URL: "http://127.0.0.1:1"})

	_, hdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	_, _, resp := callRPC(t, p, "", hdr.Get("Mcp-Session-Id"), "tools/list", nil)
	names := toolNames(t, resp)
	want := []string{"alive__echo", "alive__unique_alive"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("tools/list with dead server = %v, want %v (dead 缺席)", names, want)
	}
}

func TestAdminRegisterFlow(t *testing.T) {
	reg := registry.NewMemory()
	a := &Admin{
		Reg:          reg,
		Mgr:          &UpstreamManager{ConnectTimeout: 500 * time.Millisecond, ClientVersion: "test"},
		Token:        "secret",
		ProbeTimeout: 2 * time.Second,
	}
	alpha := startUpstream(t, "alpha", "alpha: ")

	doPost := func(path, token string, body any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		if token != "" {
			req.Header.Set("X-Register-Token", token)
		}
		rec := httptest.NewRecorder()
		a.HandleRegister(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 未授权
	code, resp := doPost("/_admin/mcp-servers", "wrong", alpha)
	if code != 401 {
		t.Fatalf("unauthorized: %d %v", code, resp)
	}

	// 正常注册
	if code, resp = doPost("/_admin/mcp-servers", "secret", alpha); code != 201 {
		t.Fatalf("register alpha: %d %v", code, resp)
	}
	if !reg.Exists("alpha") {
		t.Fatal("alpha not in registry")
	}

	// 重复注册（同名）→ 409
	if code, _ = doPost("/_admin/mcp-servers", "secret", alpha); code != 409 {
		t.Fatalf("duplicate: %d", code)
	}

	// beta 也有 echo 工具，但命名空间前缀（beta__echo vs alpha__echo）天然消歧 → 201
	beta := startUpstream(t, "beta", "beta: ")
	if code, resp = doPost("/_admin/mcp-servers", "secret", beta); code != 201 {
		t.Fatalf("beta with same tool name should register (namespace disambiguates): %d %v", code, resp)
	}

	// 坏名字 → 400
	if code, _ = doPost("/_admin/mcp-servers", "secret", registry.ServerInfo{Name: "a__b", URL: alpha.URL}); code != 400 {
		t.Fatalf("bad name: %d", code)
	}

	// 不可达 → 502
	if code, _ = doPost("/_admin/mcp-servers", "secret", registry.ServerInfo{Name: "far", InstanceID: "far-1", URL: "http://127.0.0.1:1"}); code != 502 {
		t.Fatalf("unreachable: %d", code)
	}

	// 注销
	req := httptest.NewRequest(http.MethodDelete, "/_admin/mcp-servers/alpha", nil)
	req.Header.Set("X-Register-Token", "secret")
	rec := httptest.NewRecorder()
	a.HandleDeregister(rec, req, "alpha")
	if rec.Code != 200 || reg.Exists("alpha") {
		t.Fatalf("deregister: %d", rec.Code)
	}

	// 心跳（lease 过期后重建注册）
	raw, _ := json.Marshal(alpha)
	req = httptest.NewRequest(http.MethodPost, "/_admin/mcp-servers/alpha/heartbeat", bytes.NewReader(raw))
	req.Header.Set("X-Register-Token", "secret")
	rec = httptest.NewRecorder()
	a.HandleHeartbeat(rec, req, "alpha")
	if rec.Code != 200 || !reg.Exists("alpha") {
		t.Fatalf("heartbeat: %d", rec.Code)
	}

	// 心跳名字不匹配 → 400
	req = httptest.NewRequest(http.MethodPost, "/_admin/mcp-servers/alpha/heartbeat", bytes.NewReader(raw))
	req.Header.Set("X-Register-Token", "secret")
	rec = httptest.NewRecorder()
	a.HandleHeartbeat(rec, req, "beta")
	if rec.Code != 400 {
		t.Fatalf("heartbeat mismatch: %d", rec.Code)
	}
}
