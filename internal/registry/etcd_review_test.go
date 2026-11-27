package registry

import (
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// TestApplySnapshotTriggersOnRemove 评审 #2 回归：重同步时消失的 server 必须触发 onRemove。
func TestApplySnapshotTriggersOnRemove(t *testing.T) {
	e := &Etcd{
		m:    map[string]map[string]ServerInfo{"a": {"i1": {Name: "a", InstanceID: "i1", URL: "http://x"}}},
		seen: map[string]time.Time{seenKey("a", "i1"): time.Now()},
	}
	var removed []string
	e.SetOnRemove(func(name, instanceID string) { removed = append(removed, name+"/"+instanceID) })

	// watch 断开期间 server a 被摘除，重同步得到空快照。
	e.applySnapshot(&clientv3.GetResponse{})

	if len(e.m) != 0 {
		t.Fatalf("m = %v, want empty", e.m)
	}
	if len(removed) != 1 || removed[0] != "a/i1" {
		t.Fatalf("onRemove = %v, want [a]", removed)
	}
}
