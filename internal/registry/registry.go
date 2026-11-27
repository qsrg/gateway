// Package registry 维护 MCP 服务的多实例注册表。
// key = <prefix>/<服务名>/<实例ID>；注册数据持久化在 etcd 并挂 lease。
package registry

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ServerInfo 是一个 MCP 服务实例的注册信息，也是注册/心跳 API 的请求体。
type ServerInfo struct {
	Name        string            `json:"name"`
	InstanceID  string            `json:"instanceId"`
	URL         string            `json:"url"`
	AuthHeaders map[string]string `json:"authHeaders,omitempty"`
}

// nameRE 限定 server 名字符集；"__" 是聚合工具命名空间分隔符。
var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
var instanceIDRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid server name %q: must match %s", name, nameRE.String())
	}
	if strings.Contains(name, "__") {
		return fmt.Errorf("invalid server name %q: must not contain %q (namespace separator)", name, "__")
	}
	return nil
}

func ValidateInstanceID(id string) error {
	if !instanceIDRE.MatchString(id) {
		return fmt.Errorf("invalid instance id %q: use letters, digits, '_', '.', ':', '-'", id)
	}
	return nil
}

// WithDefaults 仅用于内部测试/迁移兼容；外部注册 API 会强制要求 instanceId。
func (i ServerInfo) WithDefaults() ServerInfo {
	if i.InstanceID == "" {
		i.InstanceID = "default"
	}
	return i
}

// Registry 是服务/实例二维注册表。
type Registry interface {
	Register(ctx context.Context, info ServerInfo) error
	Deregister(ctx context.Context, name string) error
	DeregisterInstance(ctx context.Context, name, instanceID string) error
	Snapshot() map[string][]ServerInfo
	Exists(name string) bool
	InstanceExists(name, instanceID string) bool
	LastSeen(name, instanceID string) (time.Time, bool)
	SetOnRemove(fn func(name, instanceID string))
}

// Memory 是内存实现，用于测试。
type Memory struct {
	mu       sync.RWMutex
	m        map[string]map[string]ServerInfo
	seen     map[string]time.Time
	onRemove func(name, instanceID string)
}

func NewMemory() *Memory {
	return &Memory{m: make(map[string]map[string]ServerInfo), seen: make(map[string]time.Time)}
}

func seenKey(name, instanceID string) string { return name + "\x00" + instanceID }

func (m *Memory) Register(_ context.Context, info ServerInfo) error {
	info = info.WithDefaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	instances := m.m[info.Name]
	if instances == nil {
		instances = make(map[string]ServerInfo)
		m.m[info.Name] = instances
	}
	instances[info.InstanceID] = info
	m.seen[seenKey(info.Name, info.InstanceID)] = time.Now()
	return nil
}

func (m *Memory) Deregister(_ context.Context, name string) error {
	m.mu.Lock()
	instances := m.m[name]
	delete(m.m, name)
	var removed []string
	for id := range instances {
		delete(m.seen, seenKey(name, id))
		removed = append(removed, id)
	}
	fn := m.onRemove
	m.mu.Unlock()
	if fn != nil {
		for _, id := range removed {
			fn(name, id)
		}
	}
	return nil
}

func (m *Memory) DeregisterInstance(_ context.Context, name, instanceID string) error {
	m.mu.Lock()
	instances := m.m[name]
	_, existed := instances[instanceID]
	delete(instances, instanceID)
	delete(m.seen, seenKey(name, instanceID))
	if len(instances) == 0 {
		delete(m.m, name)
	}
	fn := m.onRemove
	m.mu.Unlock()
	if fn != nil && existed {
		fn(name, instanceID)
	}
	return nil
}

func (m *Memory) Snapshot() map[string][]ServerInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string][]ServerInfo, len(m.m))
	for name, instances := range m.m {
		list := make([]ServerInfo, 0, len(instances))
		for _, info := range instances {
			list = append(list, info)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].InstanceID < list[j].InstanceID })
		out[name] = list
	}
	return out
}

func (m *Memory) Exists(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.m[name]) > 0
}

func (m *Memory) InstanceExists(name, instanceID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.m[name][instanceID]
	return ok
}

func (m *Memory) LastSeen(name, instanceID string) (time.Time, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.seen[seenKey(name, instanceID)]
	return t, ok
}

func (m *Memory) SetOnRemove(fn func(name, instanceID string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onRemove = fn
}
