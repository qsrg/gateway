package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qsrg/gateway/internal/apiplane"
	"github.com/qsrg/gateway/internal/mcpplane"
	"github.com/qsrg/gateway/internal/obs"
	"github.com/qsrg/gateway/internal/registry"
)

func newTestAPI(t *testing.T) *API {
	t.Helper()
	reg := registry.NewMemory()
	dir := t.TempDir()
	routesFile := filepath.Join(dir, "routes.yaml")
	if err := os.WriteFile(routesFile, []byte("routes:\n  - prefix: /api/demo\n    stripPrefix: true\n    upstreams:\n      - http://127.0.0.1:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ap, err := apiplane.New(routesFile, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return &API{
		Reg:       reg,
		Mgr:       &mcpplane.UpstreamManager{ConnectTimeout: 100 * time.Millisecond},
		Admin:     &mcpplane.Admin{Reg: reg, Mgr: &mcpplane.UpstreamManager{ConnectTimeout: 100 * time.Millisecond}, ProbeTimeout: time.Second},
		Sessions:  mcpplane.NewSessionStore(),
		Store:     obs.Nop{},
		APIPlane:  ap,
		Instance:  "test:8080",
		Version:   "test",
		StartedAt: time.Now(),
		LogDir:    dir,
	}
}

func getJSON(t *testing.T, handler http.HandlerFunc, path string, out any) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler(rec, req)
	if out != nil && rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), out)
	}
	return rec.Code
}

func TestStatus(t *testing.T) {
	a := newTestAPI(t)
	var out map[string]any
	if code := getJSON(t, a.HandleStatus, "/_console/api/status", &out); code != 200 {
		t.Fatalf("status: %d", code)
	}
	for _, k := range []string{"instance", "version", "startedAt", "servers", "sessions", "droppedCalls", "flushFailures"} {
		if _, ok := out[k]; !ok {
			t.Fatalf("status missing field %s: %v", k, out)
		}
	}
	if out["instance"] != "test:8080" {
		t.Fatalf("instance = %v", out["instance"])
	}
}

func TestServersMaskAuthHeaders(t *testing.T) {
	a := newTestAPI(t)
	_ = a.Reg.Register(t.Context(), registry.ServerInfo{
		Name: "s1", URL: "http://127.0.0.1:1",
		AuthHeaders: map[string]string{"Authorization": "Bearer secret-token"},
	})
	var out []map[string]any
	if code := getJSON(t, a.HandleServers, "/_console/api/servers", &out); code != 200 {
		t.Fatalf("servers: %d", code)
	}
	if len(out) != 1 {
		t.Fatalf("servers len = %d", len(out))
	}
	instances := out[0]["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("instances = %v", instances)
	}
	headers := instances[0].(map[string]any)["authHeaders"].(map[string]any)
	if headers["Authorization"] != "***" {
		t.Fatalf("authHeaders not masked: %v", headers)
	}
	if strings.Contains(fmt.Sprint(out), "secret-token") {
		t.Fatal("secret leaked into console response")
	}
}

func TestSessionsKick(t *testing.T) {
	a := newTestAPI(t)
	a.Sessions.Create("")
	var out []map[string]any
	if code := getJSON(t, a.HandleSessions, "/_console/api/sessions", &out); code != 200 || len(out) != 1 {
		t.Fatalf("sessions: %d len %d", code, len(out))
	}
	sid := out[0]["id"].(string)

	req := httptest.NewRequest(http.MethodDelete, "/_console/api/sessions/"+sid, nil)
	req.Header.Set("Mcp-Session-Id", sid)
	rec := httptest.NewRecorder()
	a.HandleKickSession(rec, req, sid)
	if rec.Code != 200 {
		t.Fatalf("kick: %d", rec.Code)
	}
	if got := len(a.Sessions.List()); got != 0 {
		t.Fatalf("sessions after kick = %d", got)
	}

	// 不存在的会话 → 404
	req = httptest.NewRequest(http.MethodDelete, "/_console/api/sessions/nope", nil)
	req.Header.Set("Mcp-Session-Id", "nope")
	rec = httptest.NewRecorder()
	a.HandleKickSession(rec, req, "nope")
	if rec.Code != 404 {
		t.Fatalf("kick missing: %d", rec.Code)
	}
}

func TestCallsNoStorage(t *testing.T) {
	a := newTestAPI(t)
	var out map[string]any
	if code := getJSON(t, a.HandleCalls, "/_console/api/calls", &out); code != 503 {
		t.Fatalf("calls without storage: %d, want 503", code)
	}
	if !strings.Contains(fmt.Sprint(out["error"]), "not configured") {
		t.Fatalf("error message = %v", out["error"])
	}
}

func TestLogsTailAndLevelFilter(t *testing.T) {
	a := newTestAPI(t)
	content := `{"level":"info","content":"line-info-1"}
{"level":"error","content":"line-error-1"}
{"level":"info","content":"line-info-2"}
`
	if err := os.WriteFile(filepath.Join(a.LogDir, "access.log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Lines []string `json:"lines"`
	}
	if code := getJSON(t, a.HandleLogs, "/_console/api/logs?lines=10", &out); code != 200 {
		t.Fatalf("logs: %d", code)
	}
	if len(out.Lines) != 3 {
		t.Fatalf("lines = %d, want 3", len(out.Lines))
	}
	if code := getJSON(t, a.HandleLogs, "/_console/api/logs?level=error", &out); code != 200 {
		t.Fatal(code)
	}
	if len(out.Lines) != 1 || !strings.Contains(out.Lines[0], "line-error-1") {
		t.Fatalf("level filter = %v", out.Lines)
	}
	// 白名单外的文件 → 400
	if code := getJSON(t, a.HandleLogs, "/_console/api/logs?file=../../etc/passwd", nil); code != 400 {
		t.Fatalf("bad file: %d, want 400", code)
	}
}

func TestRoutesView(t *testing.T) {
	a := newTestAPI(t)
	var out map[string]any
	if code := getJSON(t, a.HandleRoutes, "/_console/api/routes", &out); code != 200 {
		t.Fatalf("routes: %d", code)
	}
	routes := out["routes"].([]any)
	if len(routes) != 1 {
		t.Fatalf("routes len = %d", len(routes))
	}
}
