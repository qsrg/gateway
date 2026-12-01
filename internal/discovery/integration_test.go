package discovery_test

import (
	"context"
	"os"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/qsrg/gateway/internal/discovery"
	"github.com/qsrg/gateway/pkg/apireg"
)

// TestEtcdIntegration 需要真实 etcd：ETCD_TEST_ENDPOINTS=127.0.0.1:2379。
func TestEtcdIntegration(t *testing.T) {
	endpoint := os.Getenv("ETCD_TEST_ENDPOINTS")
	if endpoint == "" {
		t.Skip("ETCD_TEST_ENDPOINTS not set; skipping discovery integration test")
	}
	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{endpoint}, DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	prefix := "/api-services-it"
	_, _ = cli.Delete(context.Background(), prefix, clientv3.WithPrefix())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	d := discovery.NewEtcd(ctx, cli, prefix)
	cancel()

	r1, err := apireg.Register(apireg.Config{Endpoints: []string{endpoint}, ServiceID: "user-api", Address: "127.0.0.1:18201", Prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close()
	r2, err := apireg.Register(apireg.Config{Endpoints: []string{endpoint}, ServiceID: "user-api", Address: "127.0.0.1:18202", Prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()

	waitFor := func(want int, msg string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(d.Resolve("user-api", "http")) != want {
			if time.Now().After(deadline) {
				t.Fatalf("timeout: %s; services = %+v", msg, d.Services())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitFor(2, "two self-registered instances discovered")
	r1.Close()
	waitFor(1, "Close revokes instance")
	r2.Close()
	waitFor(0, "all instances revoked")
}
