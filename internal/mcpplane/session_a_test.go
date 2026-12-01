package mcpplane

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qsrg/gateway/internal/registry"
)

// upstreamHandler 构造演示上游的 HTTP handler（与 startUpstream 同工具集）。
func upstreamHandler(name, echoPrefix string) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: name, Version: "test"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "echo",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"message":{"type":"string"}},"required":["message"]}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ Message string }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: echoPrefix + args.Message}}}, nil
	})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
}

// TestSessionHealingAfterUpstreamRestart A1：上游进程重启后，同一 agent 会话无需重建即可继续调用。
func TestSessionHealingAfterUpstreamRestart(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	ts := httptest.NewUnstartedServer(upstreamHandler("alpha", "alpha: "))
	ts.Listener = l
	ts.Start()
	_ = reg.Register(context.Background(), registry.ServerInfo{Name: "alpha", URL: "http://" + addr})

	_, hdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	sid := hdr.Get("Mcp-Session-Id")
	_, _, resp := callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "before"}})
	if got := textOf(t, resp); got != "alpha: before" {
		t.Fatalf("before restart: %q", got)
	}

	// 杀死上游，同一地址重启（模拟进程重启，连接全部失效）。
	ts.Close()
	l2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewUnstartedServer(upstreamHandler("alpha", "alpha-restarted: "))
	ts2.Listener = l2
	ts2.Start()
	defer ts2.Close()

	// 不重建 agent 会话，直接调用：A1 应丢弃死会话并重连。
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, resp = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "after"}})
		if got := textOf(t, resp); got == "alpha-restarted: after" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session did not heal after upstream restart, resp = %v", resp)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestCloseUpstreamOnRemove A2：注销 server 时清理存量上游会话。
func TestCloseUpstreamOnRemove(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	alpha := startUpstream(t, "alpha", "alpha: ")
	_ = reg.Register(context.Background(), alpha)
	reg.SetOnRemove(p.Store.CloseUpstreamInstance)

	_, hdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	sid := hdr.Get("Mcp-Session-Id")
	_, _, resp := callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "x"}})
	if textOf(t, resp) == "" {
		t.Fatalf("call before deregister failed: %v", resp)
	}

	sess, ok := p.Store.Get(sid)
	if !ok {
		t.Fatal("session missing")
	}
	sess.mu.Lock()
	n := len(sess.upstreams)
	sess.mu.Unlock()
	if n != 1 {
		t.Fatalf("upstreams = %d, want 1", n)
	}

	if err := reg.Deregister(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	n = len(sess.upstreams)
	sess.mu.Unlock()
	if n != 0 {
		t.Fatalf("after deregister upstreams = %d, want 0（存量上游会话应被清理）", n)
	}
}

// TestSweeperExpiresIdleSessions A3：idle 超时的会话被清扫，活跃会话保留。
func TestSweeperExpiresIdleSessions(t *testing.T) {
	st := NewSessionStore()
	st.StartSweeper(100*time.Millisecond, 30*time.Millisecond)
	idle := st.Create("")
	active := st.Create("")
	// 让 active 保持活跃直到 idle 过期。
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		st.Get(active.id)
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := st.Get(idle.id); ok {
		t.Fatal("idle session should be swept")
	}
	if _, ok := st.Get(active.id); !ok {
		t.Fatal("active session should survive")
	}
}

// TestCloseAll A4：停机回收全部会话与上游连接。
func TestCloseAll(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	alpha := startUpstream(t, "alpha", "alpha: ")
	_ = reg.Register(context.Background(), alpha)
	_, hdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	sid := hdr.Get("Mcp-Session-Id")
	_, _, _ = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "x"}})
	sess, _ := p.Store.Get(sid)

	p.Store.CloseAll()
	if got := len(p.Store.List()); got != 0 {
		t.Fatalf("sessions after CloseAll = %d, want 0", got)
	}
	sess.mu.Lock()
	n := len(sess.upstreams)
	sess.mu.Unlock()
	if n != 0 {
		t.Fatalf("upstreams after CloseAll = %d, want 0", n)
	}
}
