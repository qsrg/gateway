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

func TestAutoRouteHiddenWhenExplicitPrefixCoversIt(t *testing.T) {
	a := newTestAPI(t)
	reg := discovery.NewMemory()
	reg.Set("user-api", []discovery.Instance{{ID: "1", Address: "127.0.0.1:18201", LastSeen: time.Now()}})
	a.Discovery = reg
	file := filepath.Join(t.TempDir(), "routes.yaml")
	if err := os.WriteFile(file, []byte("routes:\n  - prefix: /api\n    upstreams:\n      - http://127.0.0.1:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ap, err := apiplane.New(file, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a.APIPlane = ap

	var out []struct {
		Routes []string `json:"routes"`
	}
	if code := getJSON(t, a.HandleAPIServices, "/_console/api/api-services", &out); code != 200 {
		t.Fatal(code)
	}
	if len(out) != 1 {
		t.Fatalf("services = %+v", out)
	}
	if strings.Contains(strings.Join(out[0].Routes, ","), "自动") {
		t.Fatalf("covered auto route must not be advertised: %+v", out[0].Routes)
	}
}
