package apiplane

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qsrg/gateway/internal/discovery"
	"github.com/qsrg/gateway/internal/obs"
)

type captureStore struct {
	obs.Nop
	mu    sync.Mutex
	calls []obs.CallRecord
}

func (c *captureStore) RecordCall(rec obs.CallRecord) {
	c.mu.Lock()
	c.calls = append(c.calls, rec)
	c.mu.Unlock()
}

func (c *captureStore) last() obs.CallRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[len(c.calls)-1]
}

func instanceFor(ts *httptest.Server, id string) discovery.Instance {
	return discovery.Instance{ID: id, Address: strings.TrimPrefix(ts.URL, "http://")}
}

func TestAutoDiscoveryRoute(t *testing.T) {
	dir := t.TempDir()
	staticUp, _ := echoUpstream(t, "static")
	file := writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api/demo\n    stripPrefix: true\n    upstreams:\n      - %s\n", staticUp.URL))
	p, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	u1, h1 := echoUpstream(t, "user-1")
	u2, h2 := echoUpstream(t, "user-2")
	reg := discovery.NewMemory()
	reg.Set("user-api", []discovery.Instance{instanceFor(u1, "i1"), instanceFor(u2, "i2")})
	reg.Set("demo", []discovery.Instance{{ID: "bad", Address: "127.0.0.1:1"}})
	p.Discovery = reg

	// 自动路由无需 routes.yaml 配置，且自动去掉 /api/<service>。
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/user-api/users/1?x=1", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"path":"/users/1"`) {
		t.Fatalf("auto route: code %d body %s", rec.Code, rec.Body)
	}
	// 根路径转发。
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/user-api", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"path":"/"`) {
		t.Fatalf("auto root: code %d body %s", rec.Code, rec.Body)
	}
	// 再请求两次，两个实例均被轮询到。
	for i := 0; i < 2; i++ {
		rec = httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/user-api/x", nil))
	}
	if atomic.LoadInt32(h1) == 0 || atomic.LoadInt32(h2) == 0 {
		t.Fatalf("auto round robin: hits %d/%d", *h1, *h2)
	}

	// 显式静态 /api/demo 优先于自动服务 demo。
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo/hello", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "static") {
		t.Fatalf("explicit route must override auto route: %d %s", rec.Code, rec.Body)
	}

	// 未知/空实例服务 503；缺服务 ID 或非法 ID 404。
	for path, want := range map[string]int{
		"/api/ghost/x":     503,
		"/api/":            404,
		"/api/Bad_Service": 404,
		"/other/x":         404,
	} {
		rec = httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw"+path, nil))
		if rec.Code != want {
			t.Fatalf("%s: code %d, want %d", path, rec.Code, want)
		}
	}
}

func TestExplicitServiceRoute(t *testing.T) {
	dir := t.TempDir()
	up, _ := echoUpstream(t, "user")
	file := writeRoutes(t, dir, "routes:\n  - prefix: /internal/user\n    service: user-api\n    stripPrefix: true\n")
	p, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	reg := discovery.NewMemory()
	reg.Set("user-api", []discovery.Instance{instanceFor(up, "i1")})
	p.Discovery = reg

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/internal/user/profile", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"path":"/profile"`) {
		t.Fatalf("explicit service route: %d %s", rec.Code, rec.Body)
	}
}

func TestInvalidServiceRouteConfig(t *testing.T) {
	dir := t.TempDir()
	file := writeRoutes(t, dir, "routes:\n  - prefix: /x\n    service: user-api\n    upstreams:\n      - http://127.0.0.1:1\n")
	if _, err := New(file, time.Second); err == nil {
		t.Fatal("service and upstreams are mutually exclusive")
	}
	file = writeRoutes(t, dir, "routes:\n  - prefix: /x\n    service: Bad_Service\n")
	if _, err := New(file, time.Second); err == nil {
		t.Fatal("invalid service id should fail")
	}
}

func TestRetryConnectFailureSwitchesInstance(t *testing.T) {
	dir := t.TempDir()
	alive, hits := echoUpstream(t, "alive")
	// 初始轮询游标使第一次请求选择第二个（死实例），重试应换到 alive。
	file := writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api/demo\n    upstreams:\n      - %s\n      - http://127.0.0.1:1\n", alive.URL))
	p, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	store := &captureStore{}
	p.Obs = store

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo/x", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "alive") {
		t.Fatalf("retry should succeed on other instance: %d %s", rec.Code, rec.Body)
	}
	call := store.last()
	if call.Attempts != 2 || !call.OK || !strings.Contains(call.Error, "first attempt") {
		t.Fatalf("call = %+v, want attempts=2 and first error retained", call)
	}
	if want := strings.TrimPrefix(alive.URL, "http://"); call.UpstreamInstance != want {
		t.Fatalf("upstream instance = %q, want %q", call.UpstreamInstance, want)
	}
	if atomic.LoadInt32(hits) != 1 {
		t.Fatalf("alive hits = %d, want 1", *hits)
	}
}

func TestNoRetryForNonIdempotentOrUpstreamResponse(t *testing.T) {
	dir := t.TempDir()
	alive, hits := echoUpstream(t, "alive")
	file := writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api/demo\n    upstreams:\n      - %s\n      - http://127.0.0.1:1\n", alive.URL))
	p, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	store := &captureStore{}
	p.Obs = store

	// POST 在死实例上连接失败也不重试。
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://gw/api/demo/orders", nil))
	if rec.Code != 502 || store.last().Attempts != 1 || atomic.LoadInt32(hits) != 0 {
		t.Fatalf("POST must not retry: code %d call %+v hits %d", rec.Code, store.last(), *hits)
	}

	// 上游已返回 500 不属于连接失败，不重试到另一实例。
	okUpstream, okHits := echoUpstream(t, "must-not-be-called")
	server500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server500.Close()
	file = writeRoutes(t, dir, fmt.Sprintf("routes:\n  - prefix: /api/demo\n    upstreams:\n      - %s\n      - %s\n", okUpstream.URL, server500.URL))
	p2, err := New(file, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	store2 := &captureStore{}
	p2.Obs = store2
	rec = httptest.NewRecorder()
	p2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo/x", nil))
	if rec.Code != 500 || store2.last().Attempts != 1 || atomic.LoadInt32(okHits) != 0 {
		t.Fatalf("upstream 500 must not retry: code %d call %+v other hits %d", rec.Code, store2.last(), *okHits)
	}
}
