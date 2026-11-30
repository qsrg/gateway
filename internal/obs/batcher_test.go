package obs

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBatcherFlushOnBatchSize(t *testing.T) {
	var mu sync.Mutex
	var batches [][]CallRecord
	done := make(chan struct{}, 1)
	b := newBatcher(func(batch []CallRecord) error {
		mu.Lock()
		cp := make([]CallRecord, len(batch))
		copy(cp, batch)
		batches = append(batches, cp)
		mu.Unlock()
		if len(batch) >= 100 {
			done <- struct{}{}
		}
		return nil
	}, 1000)
	defer b.close()

	for i := 0; i < 100; i++ {
		b.add(CallRecord{Target: "t"})
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("batch of 100 not flushed in time")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 1 || len(batches[0]) != 100 {
		t.Fatalf("batches = %d/%v, want single batch of 100", len(batches), len(batches[0]))
	}
	if b.dropped.Load() != 0 {
		t.Fatalf("dropped = %d, want 0", b.dropped.Load())
	}
}

func TestBatcherFlushOnTick(t *testing.T) {
	done := make(chan []CallRecord, 1)
	b := newBatcher(func(batch []CallRecord) error {
		select {
		case done <- batch:
		default:
		}
		return nil
	}, 1000)
	defer b.close()
	b.add(CallRecord{Target: "only-one"})
	select {
	case batch := <-done:
		if len(batch) != 1 {
			t.Fatalf("batch len = %d, want 1", len(batch))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tick flush did not happen within 1s+")
	}
}

func TestBuildWhere(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	q := Query{From: from, Plane: "mcp", Target: "demo1__", Status: "error", Instance: "host:8080"}
	where, args := buildWhere(q, true)
	for _, want := range []string{"created_at >= ?", "instance = ?", "target LIKE ?", "ok = 0", "plane = ?"} {
		if !strings.Contains(where, want) {
			t.Fatalf("where %q missing %q", where, want)
		}
	}
	if len(args) != 4 {
		t.Fatalf("args len = %d, want 4", len(args))
	}
	if args[2] != "demo1__%" {
		t.Fatalf("target arg = %v, want demo1__%%", args[2])
	}

	q2 := Query{Action: "register"}
	where2, args2 := buildWhere(q2, false)
	if !strings.Contains(where2, "action = ?") || len(args2) != 1 {
		t.Fatalf("audit where = %q args %v", where2, args2)
	}
	where3, _ := buildWhere(Query{}, true)
	if where3 != "" {
		t.Fatalf("empty query should have no WHERE, got %q", where3)
	}
}

func TestNormalizePage(t *testing.T) {
	q := Query{Page: 0, PageSize: 10000}
	normalizePage(&q)
	if q.Page != 1 || q.PageSize != 50 {
		t.Fatalf("normalizePage = %+v, want page 1 size 50", q)
	}
}

// TestMySQLIntegration 需要真实 MySQL：OBS_TEST_DSN=root:...@tcp(127.0.0.1:3306)/gateway_test?...
// 未设置时跳过（不影响 go test ./... 默认路径）。
func TestMySQLIntegration(t *testing.T) {
	dsn := os.Getenv("OBS_TEST_DSN")
	if dsn == "" {
		t.Skip("OBS_TEST_DSN not set; skipping MySQL integration test")
	}
	store, err := NewMySQL(dsn, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.db.Exec("DELETE FROM calls"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("DELETE FROM audits"); err != nil {
		t.Fatal(err)
	}

	// 同步路径：审计立即可查。
	if err := store.Audit(AuditRecord{Instance: "it:1", Action: "register", Target: "demo1", Detail: "http://x", OK: true}); err != nil {
		t.Fatal(err)
	}
	ap, err := store.QueryAudits(Query{Action: "register"})
	if err != nil {
		t.Fatal(err)
	}
	if ap.Total != 1 || len(ap.Items) != 1 || ap.Items[0].Target != "demo1" {
		t.Fatalf("audits = %+v", ap)
	}

	// 异步路径：调用信息等待 tick flush 后可查，过滤生效。
	store.RecordCall(CallRecord{Instance: "it:1", Plane: "mcp", Target: "demo1__echo", DurationMS: 12, OK: true, UpstreamInstance: "demo1-i1"})
	store.RecordCall(CallRecord{Instance: "it:1", Plane: "api", Target: "/api/demo/x", DurationMS: 3, OK: false, Error: "boom"})
	deadline := time.Now().Add(5 * time.Second)
	for {
		cp, err := store.QueryCalls(Query{})
		if err != nil {
			t.Fatal(err)
		}
		if cp.Total == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("calls not flushed, total = %d", cp.Total)
		}
		time.Sleep(100 * time.Millisecond)
	}

	cp, err := store.QueryCalls(Query{Plane: "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	if cp.Total != 1 || cp.Items[0].Target != "demo1__echo" {
		t.Fatalf("plane filter = %+v", cp)
	}
	if cp.Items[0].UpstreamInstance != "demo1-i1" {
		t.Fatalf("upstream instance = %q, want demo1-i1", cp.Items[0].UpstreamInstance)
	}
	cp, err = store.QueryCalls(Query{Status: "error"})
	if err != nil {
		t.Fatal(err)
	}
	if cp.Total != 1 || cp.Items[0].Error != "boom" {
		t.Fatalf("status filter = %+v", cp)
	}
}
