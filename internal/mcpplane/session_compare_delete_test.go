package mcpplane

import (
	"context"
	"testing"
	"time"
)

func TestCompareAndDeletePreservesNewBinding(t *testing.T) {
	st := NewSessionStore()
	sess := st.Create("")
	oldBinding := &upstreamBinding{instanceID: "old"}
	newBinding := &upstreamBinding{instanceID: "new"}
	sess.upstreams["alpha"] = newBinding

	// 旧调用清理时 map 已被替换，必须保留新绑定。
	if sess.invalidateUpstreamIf("alpha", oldBinding) {
		t.Fatal("different binding should not be invalidated")
	}
	if got := sess.binding("alpha"); got != newBinding {
		t.Fatalf("new binding was removed: %+v", got)
	}
}

func TestCompareAndDeleteRemovesFailedBinding(t *testing.T) {
	st := NewSessionStore()
	sess := st.Create("")
	info := startUpstream(t, "alpha", "alpha: ")
	if _, err := sess.upstream(context.Background(), info, &UpstreamManager{ConnectTimeout: 2 * time.Second}); err != nil {
		t.Fatal(err)
	}
	expected := sess.binding("alpha")
	if !sess.invalidateUpstreamIf("alpha", expected) {
		t.Fatal("same binding should be invalidated")
	}
	if sess.binding("alpha") != nil {
		t.Fatal("failed binding remains")
	}
}
