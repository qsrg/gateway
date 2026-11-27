package registry

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// TestEtcdStartTolerance A5：etcd 不可用时 NewEtcd 不 panic，空注册表启动。
func TestEtcdStartTolerance(t *testing.T) {
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{"127.0.0.1:1"}, // 必然不可达
		DialTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	reg, err := NewEtcd(ctx, cli, "/gateway-test-tolerance", 60)
	if err != nil {
		t.Fatalf("NewEtcd should tolerate etcd outage, got %v", err)
	}
	if got := len(reg.Snapshot()); got != 0 {
		t.Fatalf("snapshot = %d, want 0", got)
	}
}

// TestEtcdIntegration 需要真实 etcd：ETCD_TEST_ENDPOINTS=127.0.0.1:2379。
// 覆盖：注册/watch 传播/lastSeen/onRemove 回调/lease 到期自动摘除。
func TestEtcdIntegration(t *testing.T) {
	endpoints := os.Getenv("ETCD_TEST_ENDPOINTS")
	if endpoints == "" {
		t.Skip("ETCD_TEST_ENDPOINTS not set; skipping etcd integration test")
	}
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   strings.Split(endpoints, ","),
		DialTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	prefix := fmt.Sprintf("/gateway-test-%d", time.Now().UnixNano())
	defer func() {
		_, _ = cli.Delete(context.Background(), prefix, clientv3.WithPrefix())
	}()

	ctx := context.Background()
	reg, err := NewEtcd(ctx, cli, prefix, 2) // TTL=2s 便于快速验证 lease 到期
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var removed []string
	reg.SetOnRemove(func(name, instanceID string) {
		mu.Lock()
		removed = append(removed, name+"/"+instanceID)
		mu.Unlock()
	})

	waitFor := func(cond func() bool, msg string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting: %s", msg)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// 注册 → watch 传播 → Exists/LastSeen。
	info := ServerInfo{Name: "it1", InstanceID: "i1", URL: "http://127.0.0.1:1"}
	if err := reg.Register(ctx, info); err != nil {
		t.Fatal(err)
	}
	waitFor(func() bool { return reg.Exists("it1") }, "register propagated via watch")
	if _, ok := reg.LastSeen("it1", "i1"); !ok {
		t.Fatal("LastSeen not tracked after register")
	}

	// 显式注销 → onRemove 回调。
	if err := reg.Deregister(ctx, "it1"); err != nil {
		t.Fatal(err)
	}
	waitFor(func() bool { return !reg.Exists("it1") }, "deregister propagated")
	mu.Lock()
	if len(removed) != 1 || removed[0] != "it1/i1" {
		t.Fatalf("onRemove = %v, want [it1]", removed)
	}
	mu.Unlock()

	// 再注册后不续约 → lease 到期自动摘除 + onRemove 再次触发。
	if err := reg.Register(ctx, info); err != nil {
		t.Fatal(err)
	}
	waitFor(func() bool { return reg.Exists("it1") }, "re-register propagated")
	waitFor(func() bool { return !reg.Exists("it1") }, "lease expiry auto-removal (TTL=2s, no heartbeat)")
	mu.Lock()
	defer mu.Unlock()
	if len(removed) != 2 {
		t.Fatalf("onRemove after lease expiry = %v, want 2 calls", removed)
	}
}
