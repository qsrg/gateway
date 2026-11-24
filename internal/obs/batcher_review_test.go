package obs

import (
	"errors"
	"testing"
	"time"
)

// TestFlushHealthClearsAfterRecovery 评审 #3 回归：失败后成功 flush 必须清除陈旧错误。
func TestFlushHealthClearsAfterRecovery(t *testing.T) {
	fail := true
	flushed := make(chan struct{}, 1)
	b := newBatcher(func(batch []CallRecord) error {
		if fail {
			return errors.New("mysql down")
		}
		select {
		case flushed <- struct{}{}:
		default:
		}
		return nil
	}, 100)
	defer b.close()

	b.add(CallRecord{Target: "a"})
	deadline := time.Now().Add(3 * time.Second)
	for b.flushFailures.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("第一次 flush 失败未发生")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if last, _ := b.lastFlushErr.Load().(string); last != "mysql down" {
		t.Fatalf("lastFlushErr = %q, want mysql down", last)
	}

	fail = false // MySQL 恢复
	b.add(CallRecord{Target: "b"})
	select {
	case <-flushed:
	case <-time.After(3 * time.Second):
		t.Fatal("恢复后的 flush 未发生")
	}
	if last, _ := b.lastFlushErr.Load().(string); last != "" {
		t.Fatalf("恢复后 lastFlushErr = %q, want 空（陈旧错误必须清除）", last)
	}
	if b.flushFailures.Load() != 1 {
		t.Fatalf("flushFailures = %d, want 1（失败计数保留）", b.flushFailures.Load())
	}
}
