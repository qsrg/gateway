package apireg

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// TestRegistrationLifecycle 需要真实 etcd：ETCD_TEST_ENDPOINTS=127.0.0.1:2379。
func TestRegistrationLifecycle(t *testing.T) {
	endpoint := os.Getenv("ETCD_TEST_ENDPOINTS")
	if endpoint == "" {
		t.Skip("ETCD_TEST_ENDPOINTS not set")
	}
	admin, err := clientv3.New(clientv3.Config{Endpoints: []string{endpoint}, DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	ctx := context.Background()

	newRegistration := func(serviceID string) *Registration {
		t.Helper()
		r, err := Register(Config{Endpoints: []string{endpoint}, ServiceID: serviceID, Address: "127.0.0.1:18991", TTLSeconds: 30})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			r.Close()
			_, _ = admin.Delete(ctx, r.Key(), clientv3.WithPrefix())
		})
		return r
	}
	keys := func(prefix string) []*clientv3.GetResponse {
		t.Helper()
		resp, err := admin.Get(ctx, prefix, clientv3.WithPrefix())
		if err != nil {
			t.Fatal(err)
		}
		return []*clientv3.GetResponse{resp}
	}

	t.Run("re-register revokes previous lease", func(t *testing.T) {
		r := newRegistration("review-reregister")
		r.mu.Lock()
		oldLease, oldKey := r.leaseID, r.fullKey
		r.mu.Unlock()
		if err := r.register(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			resp, err := admin.Get(ctx, oldKey)
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.Kvs) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("old key %s was not revoked", oldKey)
			}
			time.Sleep(20 * time.Millisecond)
		}
		resp := keys(r.Key())[0]
		if len(resp.Kvs) != 1 {
			t.Fatalf("registration keys = %d, want 1", len(resp.Kvs))
		}
		r.mu.Lock()
		newLease := r.leaseID
		r.mu.Unlock()
		if newLease == oldLease {
			t.Fatal("re-register did not allocate a new lease")
		}
	})

	t.Run("deleted key is restored on same lease", func(t *testing.T) {
		r := newRegistration("review-key-restore")
		r.mu.Lock()
		leaseID, fullKey := r.leaseID, r.fullKey
		r.mu.Unlock()
		if _, err := admin.Delete(ctx, fullKey); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			resp, err := admin.Get(ctx, fullKey)
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.Kvs) == 1 {
				if string(resp.Kvs[0].Value) != r.address {
					t.Fatalf("restored value = %s", resp.Kvs[0].Value)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("deleted registration key was not restored")
			}
			time.Sleep(20 * time.Millisecond)
		}
		r.mu.Lock()
		gotLease := r.leaseID
		r.mu.Unlock()
		if gotLease != leaseID {
			t.Fatalf("lease changed from %d to %d; expected same-lease restore", leaseID, gotLease)
		}
	})
}

func ExampleConfig() {
	cfg := Config{
		Endpoints: []string{"127.0.0.1:2379"},
		ServiceID: "user-api",
		Address:   "127.0.0.1:8081",
	}
	fmt.Println(cfg.ServiceID)
	// Output: user-api
}
