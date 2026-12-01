package mcpplane

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/qsrg/gateway/internal/registry"
)

// TestUpstreamDoesNotBlockOthers 评审 #1 回归：死 server 的慢建连不得阻塞同会话其他 server。
func TestUpstreamDoesNotBlockOthers(t *testing.T) {
	// 黑洞地址：接受连接但永不响应 → Connect 挂起。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { time.Sleep(10 * time.Second); _ = c.Close() }()
		}
	}()

	p, _, _ := newTestPlane(t)
	sess := p.Store.Create("")
	dead := registry.ServerInfo{Name: "dead", URL: "http://" + ln.Addr().String()}
	alive := registry.ServerInfo{Name: "alive", URL: "http://127.0.0.1:1"} // 连接立即拒绝

	go func() { _, _ = sess.upstream(context.Background(), dead, p.Mgr) }()
	time.Sleep(100 * time.Millisecond) // 确保 dead 的建连已在进行

	start := time.Now()
	_, err = sess.upstream(context.Background(), alive, p.Mgr)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("alive(127.0.0.1:1) 应当连接失败")
	}
	if elapsed > time.Second {
		t.Fatalf("健康 server 的调用被死 server 阻塞了 %v（评审 #1 回归）", elapsed)
	}
	t.Logf("alive upstream() 耗时 %v，未被阻塞", elapsed)
}

// TestSweeperSkipsBusySessions 评审 #6 回归：有在途请求的会话不被 idle 清扫。
func TestSweeperSkipsBusySessions(t *testing.T) {
	st := NewSessionStore()
	st.StartSweeper(100*time.Millisecond, 30*time.Millisecond)
	busy := st.Create("")
	busy.beginRequest()

	time.Sleep(300 * time.Millisecond)
	if _, ok := st.Get(busy.id); !ok {
		t.Fatal("有在途请求的会话不应被清扫")
	}

	busy.endRequest()
	// 注意：不能用 Get 轮询（Get 会 touch 刷新活跃时间，永远等不到过期）。
	has := func() bool {
		st.mu.RLock()
		defer st.mu.RUnlock()
		_, ok := st.m[busy.id]
		return ok
	}
	deadline := time.Now().Add(2 * time.Second)
	for has() {
		if time.Now().After(deadline) {
			t.Fatal("在途结束后应恢复 idle 清扫")
		}
		time.Sleep(30 * time.Millisecond)
	}
}
