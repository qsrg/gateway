package mcpplane

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qsrg/gateway/internal/registry"
)

// gatedUpstream 包装真实 MCP 上游：release 之前所有请求（含握手）挂起；
// started 在首个请求到达时关闭，用于确定「握手进行中」的时刻。
func gatedUpstream(t *testing.T, name string) (registry.ServerInfo, <-chan struct{}, func()) {
	t.Helper()
	real := upstreamHandler(name, name+": ")
	gate := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-gate
		real.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return registry.ServerInfo{Name: name, URL: ts.URL}, started, func() { close(gate) }
}

type connectResult struct {
	cs  *mcp.ClientSession
	err error
}

// startConnect 发起一次会被 gate 卡住的建连，返回结果通道。
func startConnect(t *testing.T, p *Plane, sess *agentSession, info registry.ServerInfo) chan connectResult {
	t.Helper()
	p.Mgr.ConnectTimeout = 5 * time.Second // 给清理动作留足时间，避免 ConnectTimeout 干扰
	resCh := make(chan connectResult, 1)
	go func() {
		cs, err := sess.upstream(context.Background(), info, p.Mgr)
		resCh <- connectResult{cs, err}
	}()
	return resCh
}

func assertNotPublished(t *testing.T, sess *agentSession, resCh chan connectResult) {
	t.Helper()
	res := <-resCh
	if res.err == nil {
		t.Fatal("握手期间被清理的建连不应成功发布（评审 Critical 回归）")
	}
	// 不断言具体错误变量（保持与旧基线可编译，便于验证测试判别力）。
	sess.mu.Lock()
	n := len(sess.upstreams)
	sess.mu.Unlock()
	if n != 0 {
		t.Fatalf("upstreams = %d, want 0（清理后不得复活上游会话）", n)
	}
}

// TestConnectDuringCloseUpstream A2×握手竞态：CloseUpstream 发生在握手期间。
func TestConnectDuringCloseUpstream(t *testing.T) {
	p, _, _ := newTestPlane(t)
	info, started, release := gatedUpstream(t, "alpha")
	sess := p.Store.Create("")
	resCh := startConnect(t, p, sess, info)
	<-started
	p.Store.CloseUpstreamInstance("alpha", info.InstanceID) // 清理发生在握手进行中
	release()
	assertNotPublished(t, sess, resCh)
}

// TestConnectDuringDeleteSession A4/踢会话×握手竞态：Delete 发生在握手期间。
func TestConnectDuringDeleteSession(t *testing.T) {
	p, _, _ := newTestPlane(t)
	info, started, release := gatedUpstream(t, "alpha")
	sess := p.Store.Create("")
	resCh := startConnect(t, p, sess, info)
	<-started
	p.Store.Delete(sess.id)
	release()
	assertNotPublished(t, sess, resCh)
	if got := len(p.Store.List()); got != 0 {
		t.Fatalf("store sessions = %d, want 0", got)
	}
}

// TestConnectDuringCloseAll 停机×握手竞态：CloseAll 发生在握手期间。
func TestConnectDuringCloseAll(t *testing.T) {
	p, _, _ := newTestPlane(t)
	info, started, release := gatedUpstream(t, "alpha")
	sess := p.Store.Create("")
	resCh := startConnect(t, p, sess, info)
	<-started
	p.Store.CloseAll()
	release()
	assertNotPublished(t, sess, resCh)
	if got := len(p.Store.List()); got != 0 {
		t.Fatalf("store sessions = %d, want 0", got)
	}
}

// TestSingleFlightConnect 同会话同 server 并发建连：只有一次真实握手，所有等待者共享同一结果。
func TestSingleFlightConnect(t *testing.T) {
	p, _, _ := newTestPlane(t)
	p.Mgr.ConnectTimeout = 5 * time.Second
	real := upstreamHandler("alpha", "alpha: ")
	var initCount atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"method":"initialize"`)) {
			initCount.Add(1)
		}
		time.Sleep(30 * time.Millisecond) // 放大并发窗口
		real.ServeHTTP(w, r)
	}))
	defer ts.Close()
	info := registry.ServerInfo{Name: "alpha", URL: ts.URL}
	sess := p.Store.Create("")

	const n = 8
	results := make(chan connectResult, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cs, err := sess.upstream(context.Background(), info, p.Mgr)
			results <- connectResult{cs, err}
		}()
	}
	wg.Wait()
	close(results)

	var first *mcp.ClientSession
	for res := range results {
		if res.err != nil {
			t.Fatalf("concurrent connect err: %v", res.err)
		}
		if first == nil {
			first = res.cs
		} else if res.cs != first {
			t.Fatal("等待者未共享同一上游会话（single-flight 失效）")
		}
	}
	if got := initCount.Load(); got != 1 {
		t.Fatalf("真实 initialize 握手次数 = %d, want 1（不得重复建连）", got)
	}
}
