package mcpplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qsrg/gateway/internal/registry"
)

var (
	errSessionClosed       = errors.New("mcp session closed")
	errUpstreamInvalidated = errors.New("upstream connect invalidated by cleanup")
	errNoMCPInstance       = errors.New("no registered mcp instance")
)

func isLifecycleErr(err error) bool {
	return errors.Is(err, errSessionClosed) || errors.Is(err, errUpstreamInvalidated)
}

// upstreamBinding 把下游会话中的一个 MCP 服务固定到具体实例。
type upstreamBinding struct {
	instanceID string
	info       registry.ServerInfo
	cs         *mcp.ClientSession
}

type agentSession struct {
	id         string
	scope      string
	createdAt  time.Time
	lastActive time.Time

	mu         sync.Mutex
	upstreams  map[string]*upstreamBinding
	connecting map[string]*connectCall
	gens       map[string]uint64
	closed     bool
	inFlight   int
	hooks      *SessionHooks
}

// SessionHooks 把会话创建/更新/删除同步到全局目录；不包含任何网络状态外置。
type SessionHooks struct {
	OnCreate func(SessionView)
	OnUpdate func(SessionView)
	OnDelete func(sessionID string)
}

type connectCall struct {
	done       chan struct{}
	cs         *mcp.ClientSession
	err        error
	gen        uint64
	instanceID string
}

func (s *agentSession) touch() {
	s.mu.Lock()
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func sessionView(s *agentSession) SessionView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionView{ID: s.id, Scope: s.scope, CreatedAt: s.createdAt, LastActive: s.lastActive, Upstreams: len(s.upstreams)}
}

func (s *agentSession) notifyUpdate() {
	if s.hooks != nil && s.hooks.OnUpdate != nil {
		s.hooks.OnUpdate(sessionView(s))
	}
}

// selectInstance 使用 Rendezvous 哈希：实例上下线只影响受影响绑定，不做全局重排。
func selectInstance(sessionID, service string, instances []registry.ServerInfo) (registry.ServerInfo, bool) {
	if len(instances) == 0 {
		return registry.ServerInfo{}, false
	}
	sorted := append([]registry.ServerInfo(nil), instances...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].InstanceID < sorted[j].InstanceID })
	var selected registry.ServerInfo
	var best []byte
	for _, info := range sorted {
		score := sha256.Sum256([]byte(sessionID + "\x00" + service + "\x00" + info.InstanceID))
		if best == nil || bytes.Compare(score[:], best) > 0 {
			selected, best = info, score[:]
		}
	}
	return selected, true
}

// upstreamForService 按当前会话选择并绑定一个上游实例，并返回实际选中的实例信息。
func (s *agentSession) upstreamForService(ctx context.Context, service string, instances []registry.ServerInfo, mgr *UpstreamManager) (registry.ServerInfo, *mcp.ClientSession, error) {
	// 注册表已摘除当前绑定实例时，不等到 onRemove 才失效。
	if bound := s.binding(service); bound != nil && !containsInstance(instances, bound.info) {
		s.invalidateUpstreamInstance(service, bound.instanceID)
	}
	info, ok := selectInstance(s.id, service, instances)
	if !ok {
		return registry.ServerInfo{}, nil, fmt.Errorf("%w: %s", errNoMCPInstance, service)
	}
	cs, err := s.upstream(ctx, info, mgr)
	return info, cs, err
}

func containsInstance(instances []registry.ServerInfo, expected registry.ServerInfo) bool {
	for _, info := range instances {
		if info.InstanceID == expected.InstanceID && info.URL == expected.URL && maps.Equal(info.AuthHeaders, expected.AuthHeaders) {
			return true
		}
	}
	return false
}

func (s *agentSession) binding(service string) *upstreamBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upstreams[service]
}

// upstream 获取或建立到指定实例的上游会话。建连与关闭在锁外执行。
func (s *agentSession) upstream(ctx context.Context, info registry.ServerInfo, mgr *UpstreamManager) (*mcp.ClientSession, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errSessionClosed
	}
	if binding, ok := s.upstreams[info.Name]; ok {
		s.mu.Unlock()
		return binding.cs, nil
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
	call := &connectCall{done: make(chan struct{}), gen: s.gens[info.Name], instanceID: info.InstanceID}
	if s.connecting == nil {
		s.connecting = make(map[string]*connectCall)
	}
	s.connecting[info.Name] = call
	s.mu.Unlock()

	cs, err := mgr.Connect(ctx, info)

	s.mu.Lock()
	stale := s.closed || s.gens[info.Name] != call.gen
	if stale && err == nil {
		if s.closed {
			err = errSessionClosed
		} else {
			err = errUpstreamInvalidated
		}
	}
	call.cs, call.err = cs, err
	if stale {
		call.cs = nil
	} else if err == nil {
		s.upstreams[info.Name] = &upstreamBinding{instanceID: info.InstanceID, info: info, cs: cs}
	}
	delete(s.connecting, info.Name)
	close(call.done)
	s.mu.Unlock()

	if stale && cs != nil {
		_ = cs.Close()
	}
	if stale {
		return nil, err
	}
	if err == nil {
		s.notifyUpdate()
	}
	return cs, err
}

// invalidateUpstreamIf 仅在当前仍是失败调用实际使用的绑定时清理。
// 若其他并发调用已换成新绑定，旧调用的失败不得误删它。
func (s *agentSession) invalidateUpstreamIf(name string, expected *upstreamBinding) bool {
	if expected == nil {
		return false
	}
	s.mu.Lock()
	current := s.upstreams[name]
	if current != expected {
		s.mu.Unlock()
		return false
	}
	s.gens[name]++
	delete(s.upstreams, name)
	s.mu.Unlock()
	_ = expected.cs.Close()
	s.notifyUpdate()
	return true
}

// invalidateUpstreamInstance 仅清理绑定指定实例的会话；进行中的同实例握手也作废。
func (s *agentSession) invalidateUpstreamInstance(name, instanceID string) {
	s.mu.Lock()
	binding, bound := s.upstreams[name]
	_, connecting := s.connecting[name]
	shouldInvalidate := (bound && binding.instanceID == instanceID) ||
		(connecting && s.connecting[name].instanceID == instanceID)
	if !shouldInvalidate {
		s.mu.Unlock()
		return
	}
	s.gens[name]++
	if bound {
		delete(s.upstreams, name)
	}
	s.mu.Unlock()
	if bound {
		_ = binding.cs.Close()
		s.notifyUpdate()
	}
}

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
	s.closed = true
	bindings := make([]*upstreamBinding, 0, len(s.upstreams))
	for name, binding := range s.upstreams {
		bindings = append(bindings, binding)
		delete(s.upstreams, name)
	}
	s.mu.Unlock()
	for _, binding := range bindings {
		_ = binding.cs.Close()
	}
}

// SessionStore 保存本网关实例的下游会话。
type SessionStore struct {
	mu    sync.RWMutex
	m     map[string]*agentSession
	hooks SessionHooks
}

func NewSessionStore() *SessionStore {
	return &SessionStore{m: make(map[string]*agentSession)}
}

func (st *SessionStore) SetHooks(hooks SessionHooks) {
	st.mu.Lock()
	st.hooks = hooks
	st.mu.Unlock()
}

func (st *SessionStore) Create(scope string, seed ...string) *agentSession {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	randomID := hex.EncodeToString(buf)
	id := randomID
	// 前置 LB 在 initialize 时传入与本次哈希相同的 seed，保证后续 Mcp-Session-Id 仍命中该实例。
	if len(seed) > 0 && len(seed[0]) == 32 {
		if _, err := hex.DecodeString(seed[0]); err == nil {
			id = seed[0]
		}
	}
	now := time.Now()
	s := &agentSession{
		id:         id,
		scope:      scope,
		createdAt:  now,
		lastActive: now,
		upstreams:  make(map[string]*upstreamBinding),
		connecting: make(map[string]*connectCall),
		gens:       make(map[string]uint64),
		hooks:      &st.hooks,
	}
	st.mu.Lock()
	if _, exists := st.m[id]; exists {
		id = randomID // 重复 seed 不覆盖旧会话
	}
	s.id = id
	st.m[s.id] = s
	st.mu.Unlock()
	if st.hooks.OnCreate != nil {
		st.hooks.OnCreate(sessionView(s))
	}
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
		if st.hooks.OnDelete != nil {
			st.hooks.OnDelete(id)
		}
	}
	return ok
}

// CloseUpstreamInstance 只清理绑定被摘除实例的会话。
func (st *SessionStore) CloseUpstreamInstance(name, instanceID string) {
	st.mu.RLock()
	sessions := make([]*agentSession, 0, len(st.m))
	for _, s := range st.m {
		sessions = append(sessions, s)
	}
	st.mu.RUnlock()
	for _, s := range sessions {
		s.invalidateUpstreamInstance(name, instanceID)
	}
}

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
				if st.hooks.OnDelete != nil {
					st.hooks.OnDelete(s.id)
				}
			}
		}
	}()
}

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
		if st.hooks.OnDelete != nil {
			st.hooks.OnDelete(s.id)
		}
	}
}

// SessionView 是控制台会话列表的只读视图。
type SessionView struct {
	ID            string    `json:"id"`
	Scope         string    `json:"scope"`
	CreatedAt     time.Time `json:"createdAt"`
	LastActive    time.Time `json:"lastActive"`
	Upstreams     int       `json:"upstreams"`
	OwnerInstance string    `json:"ownerInstance,omitempty"`
}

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
