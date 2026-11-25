package apiplane

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func echoUpstream(t *testing.T, tag string) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		fmt.Fprintf(w, `{"upstream":%q,"path":%q}`, tag, r.URL.Path)
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

func writeRoutes(t *testing.T, dir string, content string) string {
	t.Helper()
	file := filepath.Join(dir, "routes.yaml")
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestProxyPrefixAndStrip(t *testing.T) {
	dir := t.TempDir()
	up, _ := echoUpstream(t, "u1")
	file := writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api/demo\n    stripPrefix: true\n    upstreams:\n      - %s\n", up.URL))

	p, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	// 命中：去前缀转发
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo/hello?x=1", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d, body %s", rec.Code, rec.Body)
	}
	if want := `{"upstream":"u1","path":"/hello"}`; rec.Body.String() != want {
		t.Fatalf("body = %s, want %s", rec.Body, want)
	}

	// 段边界：/api/demo2 不匹配静态 /api/demo，而进入自动发现路由；
	// demo2 无注册实例，因此 503（ADR-0004）。
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo2/hello", nil))
	if rec.Code != 503 {
		t.Fatalf("segment boundary/auto route: code %d, want 503", rec.Code)
	}

	// 精确命中前缀本身
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo", nil))
	if rec.Code != 200 {
		t.Fatalf("exact prefix: code %d", rec.Code)
	}

	// 不带去前缀
	file = writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api/demo\n    upstreams:\n      - %s\n", up.URL))
	if err := p.load(); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo/hello", nil))
	if want := `{"upstream":"u1","path":"/api/demo/hello"}`; rec.Body.String() != want {
		t.Fatalf("no-strip body = %s, want %s", rec.Body, want)
	}
}

func TestRoundRobin(t *testing.T) {
	dir := t.TempDir()
	up1, h1 := echoUpstream(t, "u1")
	up2, h2 := echoUpstream(t, "u2")
	file := writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api\n    upstreams:\n      - %s\n      - %s\n", up1.URL, up2.URL))
	p, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/x", nil))
		if rec.Code != 200 {
			t.Fatalf("code %d", rec.Code)
		}
	}
	if atomic.LoadInt32(h1) != 3 || atomic.LoadInt32(h2) != 3 {
		t.Fatalf("round robin hits: u1=%d u2=%d, want 3/3", *h1, *h2)
	}
}

func TestUpstreamUnreachable(t *testing.T) {
	dir := t.TempDir()
	file := writeRoutes(t, dir, "routes:\n  - prefix: /api\n    upstreams:\n      - http://127.0.0.1:1\n")
	p, err := New(file, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/x", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("code %d, want 502", rec.Code)
	}
}

func TestInvalidRouteFile(t *testing.T) {
	dir := t.TempDir()
	file := writeRoutes(t, dir, "routes:\n  - prefix: noslash\n    upstreams:\n      - http://127.0.0.1:1\n")
	if _, err := New(file, time.Second); err == nil {
		t.Fatal("invalid route file should fail to load")
	}
}
