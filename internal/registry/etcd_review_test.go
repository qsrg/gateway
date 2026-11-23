package registry

import (
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// TestApplySnapshotTriggersOnRemove 评审 #2 回归：重同步时消失的 server 必须触发 onRemove。
func TestApplySnapshotTriggersOnRemove(t *testing.T) {
	e := &Etcd{
		m:    map[string]ServerInfo{"a": {Name: "a", URL: "http://x"}},
		seen: map[string]time.Time{"a": time.Now()},
	}
	var removed []string
	e.SetOnRemove(func(name string) { removed = append(removed, name) })

	// watch 断开期间 server a 被摘除，重同步得到空快照。
	e.applySnapshot(&clientv3.GetResponse{})

	if len(e.m) != 0 {
		t.Fatalf("m = %v, want empty", e.m)
	}
	if len(removed) != 1 || removed[0] != "a" {
		t.Fatalf("onRemove = %v, want [a]", removed)
	}
}
