package apiplane

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRootAndTrailingSlashPrefixes(t *testing.T) {
	up, _ := echoUpstream(t, "root")
	file := writeRoutes(t, t.TempDir(), fmt.Sprintf("routes:\n  - prefix: /\n    upstreams:\n      - %s\n", up.URL))
	p, err := New(file, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/orders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("root prefix should match /orders, got %d", rec.Code)
	}

	// 末尾斜杠在加载时规范化，且规范化后重复配置必须被拒绝。
	file = writeRoutes(t, t.TempDir(), fmt.Sprintf("routes:\n  - prefix: /api/demo/\n    stripPrefix: true\n    upstreams:\n      - %s\n", up.URL))
	p, err = New(file, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://gw/api/demo/orders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("trailing-slash prefix should match, got %d", rec.Code)
	}
	file = writeRoutes(t, t.TempDir(), fmt.Sprintf("routes:\n  - prefix: /api/demo\n    upstreams:\n      - %s\n  - prefix: /api/demo/\n    upstreams:\n      - %s\n", up.URL, up.URL))
	if _, err := New(file, time.Second); err == nil {
		t.Fatal("normalized duplicate prefixes should fail validation")
	}
}
