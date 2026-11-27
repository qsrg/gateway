package sessiondir

import (
	"context"
	"os"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func TestApplyEventAndSnapshot(t *testing.T) {
	d := &Directory{prefix: "/mcp-gateway/session-directory", entries: make(map[string]Entry)}
	put := &clientv3.Event{Type: clientv3.EventTypePut, Kv: &mvccpb.KeyValue{
		Key:   []byte("/mcp-gateway/session-directory/gw-a/S1"),
		Value: []byte(`{"id":"S1","ownerInstance":"gw-a","scope":"","createdAt":"2026-11-27T00:00:00Z"}`),
	}}
	d.applyEvent(put)
	if got := d.List(); len(got) != 1 || got[0].OwnerInstance != "gw-a" {
		t.Fatalf("entries = %+v", got)
	}
	d.applyEvent(&clientv3.Event{Type: clientv3.EventTypeDelete, Kv: &mvccpb.KeyValue{Key: []byte("/mcp-gateway/session-directory/gw-a/S1")}})
	if len(d.List()) != 0 {
		t.Fatal("delete did not remove directory entry")
	}
}

// TestDirectoryIntegration 验证两个实例的全局可见、主动删除和实例 lease 清理。
func TestDirectoryIntegration(t *testing.T) {
	endpoint := os.Getenv("ETCD_TEST_ENDPOINTS")
	if endpoint == "" {
		t.Skip("ETCD_TEST_ENDPOINTS not set")
	}
	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{endpoint}, DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx := context.Background()
	_, _ = cli.Delete(ctx, "/mcp-gateway/session-directory-it/", clientv3.WithPrefix())

	d1 := New(ctx, cli, "/mcp-gateway/session-directory-it", "gw-a", 30)
	defer d1.Close()
	d2 := New(ctx, cli, "/mcp-gateway/session-directory-it", "gw-b", 30)
	d1.Publish(Entry{ID: "S1", CreatedAt: time.Now()})
	d2.Publish(Entry{ID: "S2", CreatedAt: time.Now()})

	waitLen := func(d *Directory, want int, msg string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(d.List()) != want {
			if time.Now().After(deadline) {
				t.Fatalf("%s: entries = %+v", msg, d.List())
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	waitLen(d1, 2, "first instance global view")
	waitLen(d2, 2, "second instance global view")

	d1.Unpublish("S1")
	waitLen(d2, 1, "normal session removal propagates")

	// owner 优雅关闭会 Revoke 实例 lease，另一个实例目录应自动清空。
	d2.Close()
	waitLen(d1, 0, "owner lease revocation cleans directory")
}
