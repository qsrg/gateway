package mcpplane

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/qsrg/gateway/internal/registry"
)

func TestMultiInstanceBindingAndRemoval(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	reg.SetOnRemove(p.Store.CloseUpstreamInstance)
	a1 := startUpstream(t, "alpha", "a1: ")
	a2 := startUpstream(t, "alpha", "a2: ")
	a2.InstanceID = "alpha-2"
	_ = reg.Register(context.Background(), a1)
	_ = reg.Register(context.Background(), a2)

	_, hdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	sid := hdr.Get("Mcp-Session-Id")
	sess, _ := p.Store.Get(sid)

	// 同服务两个实例不能把同一工具重复聚合。
	_, _, resp := callRPC(t, p, "", sid, "tools/list", nil)
	names := toolNames(t, resp)
	if fmt.Sprint(names) != fmt.Sprint([]string{"alpha__echo", "alpha__unique_alpha"}) {
		t.Fatalf("aggregate tools = %v", names)
	}

	// 同会话重复调用保持同一上游实例。
	_, _, resp = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "x"}})
	firstText := textOf(t, resp)
	bound := sess.binding("alpha")
	if bound == nil {
		t.Fatal("no upstream binding created")
	}
	boundID := bound.instanceID
	for i := 0; i < 4; i++ {
		_, _, resp = callRPC(t, p, "", sid, "tools/call", map[string]any{"name": "alpha__echo", "arguments": map[string]any{"message": "x"}})
		if got := textOf(t, resp); got != firstText {
			t.Fatalf("binding switched: %q -> %q", firstText, got)
		}
	}

	// 摘除非绑定实例不影响当前会话。
	otherID := "alpha-1"
	if boundID == otherID {
		otherID = "alpha-2"
	}
	if err := reg.DeregisterInstance(context.Background(), "alpha", otherID); err != nil {
		t.Fatal(err)
	}
	if sess.binding("alpha") == nil {
		t.Fatal("unrelated instance removal cleared active binding")
	}

	// 摘除绑定实例才精确清理。
	if err := reg.DeregisterInstance(context.Background(), "alpha", boundID); err != nil {
		t.Fatal(err)
	}
	if sess.binding("alpha") != nil {
		t.Fatal("bound instance removal did not clear binding")
	}
}

func TestRendezvousDistribution(t *testing.T) {
	instances := []registry.ServerInfo{{InstanceID: "a"}, {InstanceID: "b"}, {InstanceID: "c"}}
	seen := map[string]bool{}
	for i := 0; i < 30; i++ {
		sid := fmt.Sprintf("session-%d", i)
		first, ok := selectInstance(sid, "alpha", instances)
		if !ok {
			t.Fatal("no instance")
		}
		again, _ := selectInstance(sid, "alpha", instances)
		if first.InstanceID != again.InstanceID {
			t.Fatal("same session is not stable")
		}
		seen[first.InstanceID] = true
	}
	if len(seen) < 2 {
		t.Fatalf("sessions not distributed across instances: %v", seen)
	}
}

func TestAdminMultiInstanceRegistration(t *testing.T) {
	reg := registry.NewMemory()
	a := &Admin{Reg: reg, Mgr: &UpstreamManager{ConnectTimeout: 500 * time.Millisecond}, ProbeTimeout: 2 * time.Second}
	i1 := startUpstream(t, "alpha", "a1: ")
	i2 := startUpstream(t, "alpha", "a2: ")
	i2.InstanceID = "alpha-2"

	doPost := func(info registry.ServerInfo) int {
		status, _ := a.DoRegister(context.Background(), "127.0.0.1", info)
		return status
	}
	if code := doPost(i1); code != 201 {
		t.Fatalf("i1 = %d", code)
	}
	if code := doPost(i2); code != 201 {
		t.Fatalf("same service second instance = %d", code)
	}
	if code := doPost(i1); code != 409 {
		t.Fatalf("duplicate instance = %d", code)
	}
	if got := len(reg.Snapshot()["alpha"]); got != 2 {
		t.Fatalf("instances = %d", got)
	}

	status, _ := a.DoDeregisterInstance(context.Background(), "127.0.0.1", "alpha", "alpha-1")
	if status != 200 || len(reg.Snapshot()["alpha"]) != 1 {
		t.Fatalf("instance deregister failed: %d", status)
	}
	if !reg.InstanceExists("alpha", "alpha-2") {
		t.Fatal("unrelated instance removed")
	}
}
