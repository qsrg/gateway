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
	id        string
	scope     string
	createdAt time.Time
	lastActive time.Time

	mu        sync.Mutex
	upstreams map[string]*mcp.ClientSession
}

func (s *agentSession) touch() {
	s.mu.Lock()
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func (s *agentSession) upstream(ctx context.Context, info registry.ServerInfo, mgr *UpstreamManager) (*mcp.ClientSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cs, ok := s.upstreams[info.Name]; ok {
		return cs, nil
	}
	cs, err := mgr.Connect(ctx, info)
	if err != nil {
		return nil, err
	}
	s.upstreams[info.Name] = cs
	return cs, nil
}

func (s *agentSession) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, cs := range s.upstreams {
		if err := cs.Close(); err != nil {
			_ = err // 关闭失败不影响其余会话回收
		}
		delete(s.upstreams, name)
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
