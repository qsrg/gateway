package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qsrg/gateway/internal/apiplane"
	"github.com/qsrg/gateway/internal/discovery"
)

func TestAPIServicesView(t *testing.T) {
	a := newTestAPI(t)
	reg := discovery.NewMemory()
	reg.Set("user-api", []discovery.Instance{
		{ID: "2", Address: "10.0.0.2:8081", LastSeen: time.Now()},
		{ID: "1", Address: "10.0.0.1:8081", LastSeen: time.Now()},
	})
	a.Discovery = reg

	// 再配一条显式 service 路由，并引用一个当前无实例的服务。
	file := filepath.Join(t.TempDir(), "routes.yaml")
	content := "routes:\n  - prefix: /internal/user\n    service: user-api\n  - prefix: /api/ghost\n    service: ghost\n"
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ap, err := apiplane.New(file, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a.APIPlane = ap

	var out []struct {
		ID        string   `json:"id"`
		Instances []any    `json:"instances"`
		Routes    []string `json:"routes"`
	}
	if code := getJSON(t, a.HandleAPIServices, "/_console/api/api-services", &out); code != 200 {
		t.Fatalf("api services: %d", code)
	}
	if len(out) != 2 {
		t.Fatalf("services = %+v, want registered + explicitly referenced empty service", out)
	}
	if out[0].ID != "ghost" || len(out[0].Instances) != 0 {
		t.Fatalf("ghost = %+v", out[0])
	}
	if out[1].ID != "user-api" || len(out[1].Instances) != 2 {
		t.Fatalf("user-api = %+v", out[1])
	}
	joined := strings.Join(out[1].Routes, ",")
	for _, want := range []string{"/internal/user", "/api/user-api/**（自动）"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("routes %v missing %s", out[1].Routes, want)
		}
	}
}
