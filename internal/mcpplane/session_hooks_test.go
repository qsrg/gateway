package mcpplane

import (
	"context"
	"testing"
	"time"
)

func TestSessionLifecycleHooks(t *testing.T) {
	st := NewSessionStore()
	var created, updated, deleted int
	st.SetHooks(SessionHooks{
		OnCreate: func(SessionView) { created++ },
		OnUpdate: func(SessionView) { updated++ },
		OnDelete: func(string) { deleted++ },
	})
	sess := st.Create("")
	if created != 1 {
		t.Fatalf("create hooks = %d", created)
	}
	info := startUpstream(t, "alpha", "alpha: ")
	if _, err := sess.upstream(context.Background(), info, &UpstreamManager{ConnectTimeout: 2 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if updated == 0 {
		t.Fatal("upstream binding did not publish metadata update")
	}
	if !st.Delete(sess.id) || deleted != 1 {
		t.Fatalf("delete hooks = %d", deleted)
	}
}
