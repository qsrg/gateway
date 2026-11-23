package mcpplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gateway/internal/registry"
)

// agentSession 是一个下游（Agent）会话。
// scope 为空表示聚合端点（/mcp）上的会话；非空表示直连端点（/mcp/{server}）上的会话。
// 上游会话按需惰性建立（设计共识 Q4），网关重启后会话全部失效。
type agentSession struct {
	id         string
	scope      string
	createdAt  time.Time
	lastActive time.Time

	mu         sync.Mutex
	upstreams  map[string]*mcp.ClientSession
	connecting map[string]*connectCall
	inFlight   int // 在途请求数（A3/评审#6：清扫时跳过有在途请求的会话）
}

// connectCall 是 single-flight 建连占位：同一（会话, server）同时只有一个建连进行，
// 等待者不持锁、不重复建连，直接共享结果。
type connectCall struct {
	done chan struct{}
	cs   *mcp.ClientSession
	err  error
}

func (s *agentSession) touch() {
	s.mu.Lock()
	s.lastActive = time.Now()
	s.mu.Unlock()
}

// upstream 获取或建立上游会话。建连与关闭都在锁外执行：
// 锁只保护 map 读写，避免死 server 的慢握手阻塞同会话其他 server 的调用（评审 #1）。
func (s *agentSession) upstream(ctx context.Context, info registry.ServerInfo, mgr *UpstreamManager) (*mcp.ClientSession, error) {
	s.mu.Lock()
	if cs, ok := s.upstreams[info.Name]; ok {
		s.mu.Unlock()
		return cs, nil
	}
	if call, ok := s.connecting[info.Name]; ok {
		s.mu.Unlock()
		select {
		case <-call.done:
			return call.cs, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &connectCall{done: make(chan struct{})}
	s.connecting[info.Name] = call
	s.mu.Unlock()

	cs, err := mgr.Connect(ctx, info)

	s.mu.Lock()
	call.cs, call.err = cs, err
	if err == nil {
		s.upstreams[info.Name] = cs
	}
	delete(s.connecting, info.Name)
	close(call.done)
	s.mu.Unlock()
	return cs, err
}

// invalidateUpstream 丢弃并关闭某个上游会话（A1 会话自愈/A2 注销清理）。
// 下次用到时会惰性重建。Close 在锁外执行（可能阻塞网络）。
func (s *agentSession) invalidateUpstream(name string) {
	s.mu.Lock()
	cs, ok := s.upstreams[name]
	if ok {
		delete(s.upstreams, name)
	}
	s.mu.Unlock()
	if ok {
		_ = cs.Close()
	}
}

// beginRequest/endRequest 标记在途请求：sweeper 跳过有在途请求的会话（评审 #6），
// 避免长调用被 idle 清扫误杀。
func (s *agentSession) beginRequest() {
	s.mu.Lock()
	s.inFlight++
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func (s *agentSession) endRequest() {
	s.mu.Lock()
	s.inFlight--
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func (s *agentSession) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight > 0
}

func (s *agentSession) idleFor(now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Sub(s.lastActive)
}

func (s *agentSession) close() {
	s.mu.Lock()
	sessions := make([]*mcp.ClientSession, 0, len(s.upstreams))
	for name, cs := range s.upstreams {
		sessions = append(sessions, cs)
		delete(s.upstreams, name)
	}
	s.mu.Unlock()
	for _, cs := range sessions {
		_ = cs.Close()
	}
}

// SessionStore 保存下游会话。MVP 单实例，映射放内存（设计共识 Q4）。
type SessionStore struct {
	mu sync.RWMutex
	m  map[string]*agentSession
}

func NewSessionStore() *SessionStore {
	return &SessionStore{m: make(map[string]*agentSession)}
}

func (st *SessionStore) Create(scope string) *agentSession {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	now := time.Now()
	s := &agentSession{
		id:         hex.EncodeToString(buf),
		scope:      scope,
		createdAt:  now,
		lastActive: now,
		upstreams:  make(map[string]*mcp.ClientSession),
		connecting: make(map[string]*connectCall),
	}
	st.mu.Lock()
	st.m[s.id] = s
	st.mu.Unlock()
	return s
}

func (st *SessionStore) Get(id string) (*agentSession, bool) {
	st.mu.RLock()
	s, ok := st.m[id]
	st.mu.RUnlock()
	if ok {
		s.touch()
	}
	return s, ok
}

func (st *SessionStore) Delete(id string) bool {
	st.mu.Lock()
	s, ok := st.m[id]
	if ok {
		delete(st.m, id)
	}
	st.mu.Unlock()
	if ok {
		s.close()
	}
	return ok
}

// CloseUpstream 关闭所有下游会话中指向某 server 的上游连接（A2：注销/摘除时调用）。
func (st *SessionStore) CloseUpstream(name string) {
	st.mu.RLock()
	sessions := make([]*agentSession, 0, len(st.m))
	for _, s := range st.m {
		sessions = append(sessions, s)
	}
	st.mu.RUnlock()
	for _, s := range sessions {
		s.invalidateUpstream(name)
	}
}

// StartSweeper 周期清扫 idle 超时的下游会话（A3），过期即关闭并回收上游连接。
// 有在途请求的会话跳过（评审 #6）。
func (st *SessionStore) StartSweeper(ttl, interval time.Duration) {
	go func() {
		for now := range time.Tick(interval) {
			var expired []*agentSession
			st.mu.Lock()
			for id, s := range st.m {
				if s.busy() {
					continue
				}
				if s.idleFor(now) > ttl {
					expired = append(expired, s)
					delete(st.m, id)
				}
			}
			st.mu.Unlock()
			for _, s := range expired {
				s.close()
			}
		}
	}()
}

// CloseAll 关闭全部下游会话（A4：优雅停机时调用）。
func (st *SessionStore) CloseAll() {
	st.mu.Lock()
	sessions := make([]*agentSession, 0, len(st.m))
	for _, s := range st.m {
		sessions = append(sessions, s)
	}
	st.m = make(map[string]*agentSession)
	st.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

// SessionView 是控制台会话列表的只读视图。
type SessionView struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope"` // 空 = 聚合端点
	CreatedAt  time.Time `json:"createdAt"`
	LastActive time.Time `json:"lastActive"`
	Upstreams  int       `json:"upstreams"`
}

// List 返回当前活跃会话列表（按创建时间倒序）。
func (st *SessionStore) List() []SessionView {
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := make([]SessionView, 0, len(st.m))
	for _, s := range st.m {
		s.mu.Lock()
		out = append(out, SessionView{
			ID:         s.id,
			Scope:      s.scope,
			CreatedAt:  s.createdAt,
			LastActive: s.lastActive,
			Upstreams:  len(s.upstreams),
		})
		s.mu.Unlock()
	}
	sortSessionsByCreatedAt(out)
	return out
}

func sortSessionsByCreatedAt(v []SessionView) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j].CreatedAt.After(v[j-1].CreatedAt); j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}
