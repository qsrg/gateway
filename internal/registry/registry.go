// Package registry 维护 MCP Server 的注册表。
// 语义见 docs/adr/0002-dynamic-registration-lease-heartbeat.md：
// 注册数据持久化在 etcd 并挂 lease，心跳续约，到期自动摘除。
package registry

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ServerInfo 是一条 MCP Server 注册信息，也是注册/心跳 API 的请求体。
type ServerInfo struct {
	Name        string            `json:"name"`
	URL         string            `json:"url"`
	AuthHeaders map[string]string `json:"authHeaders,omitempty"`
}

// nameRE 限定 server 名字符集；"__" 被单独禁止，因为它聚合工具命名空间分隔符。
var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid server name %q: must match %s", name, nameRE.String())
	}
	if strings.Contains(name, "__") {
		return fmt.Errorf("invalid server name %q: must not contain %q (namespace separator)", name, "__")
	}
	return nil
}

// Registry 是注册表的存储抽象。Register 是幂等 upsert（刷新 lease），
// 心跳在语义上等价于 Register，区别只在管理层的校验。
type Registry interface {
	Register(ctx context.Context, info ServerInfo) error
	Deregister(ctx context.Context, name string) error
	Snapshot() map[string]ServerInfo
	Exists(name string) bool
	// LastSeen 返回最近一次观察到该 server 注册刷新（PUT 事件/注册/心跳）的时间。
	LastSeen(name string) (time.Time, bool)
	// SetOnRemove 注册 server 被移除（注销或 lease 到期）时的回调（A2：用于清理存量上游会话）。
	SetOnRemove(fn func(name string))
}

// Memory 是内存实现，用于测试。
type Memory struct {
	mu       sync.RWMutex
	m        map[string]ServerInfo
	seen     map[string]time.Time
	onRemove func(name string)
}

func NewMemory() *Memory {
	return &Memory{m: make(map[string]ServerInfo), seen: make(map[string]time.Time)}
}

func (m *Memory) Register(_ context.Context, info ServerInfo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[info.Name] = info
	m.seen[info.Name] = time.Now()
	return nil
}

func (m *Memory) Deregister(_ context.Context, name string) error {
	m.mu.Lock()
	delete(m.m, name)
	delete(m.seen, name)
	fn := m.onRemove
	m.mu.Unlock()
	if fn != nil {
		fn(name)
	}
	return nil
}

func (m *Memory) Snapshot() map[string]ServerInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]ServerInfo, len(m.m))
	for k, v := range m.m {
		out[k] = v
	}
	return out
}

func (m *Memory) Exists(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.m[name]
	return ok
}

func (m *Memory) LastSeen(name string) (time.Time, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.seen[name]
	return t, ok
}

func (m *Memory) SetOnRemove(fn func(name string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onRemove = fn
}
