package mcpplane

import (
	"testing"

	"github.com/qsrg/gateway/internal/obs"
)

type observabilityStore struct {
	obs.Nop
	calls []obs.CallRecord
}

func (s *observabilityStore) RecordCall(rec obs.CallRecord) { s.calls = append(s.calls, rec) }

func TestMCPCallRecordsUpstreamInstance(t *testing.T) {
	p, reg, _ := newTestPlane(t)
	info := startUpstream(t, "alpha", "alpha: ")
	if err := reg.Register(t.Context(), info); err != nil {
		t.Fatal(err)
	}
	store := &observabilityStore{}
	p.Obs = store
	_, hdr, _ := callRPC(t, p, "", "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	_, _, resp := callRPC(t, p, "", hdr.Get("Mcp-Session-Id"), "tools/call", map[string]any{
		"name": "alpha__echo", "arguments": map[string]any{"message": "x"},
	})
	if textOf(t, resp) == "" {
		t.Fatalf("call failed: %v", resp)
	}
	if len(store.calls) != 1 || store.calls[0].UpstreamInstance != info.InstanceID {
		t.Fatalf("calls = %+v, want upstream instance %s", store.calls, info.InstanceID)
	}
}
