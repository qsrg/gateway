package registry

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Etcd 是服务/实例二维注册表：key = prefix/name/instanceID。
// 旧单实例 key 不再读取。watch 断开后用快照重同步并触发精确的实例清理回调。
type Etcd struct {
	cli    *clientv3.Client
	prefix string
	ttl    int

	mu       sync.RWMutex
	m        map[string]map[string]ServerInfo
	seen     map[string]time.Time
	onRemove func(name, instanceID string)
}

func NewEtcd(ctx context.Context, cli *clientv3.Client, prefix string, ttl int) (*Etcd, error) {
	e := &Etcd{
		cli:    cli,
		prefix: strings.TrimRight(prefix, "/"),
		ttl:    ttl,
		m:      make(map[string]map[string]ServerInfo),
		seen:   make(map[string]time.Time),
	}
	resp, err := cli.Get(ctx, e.prefix+"/", clientv3.WithPrefix())
	if err != nil {
		logx.Errorf("[registry] initial snapshot failed (%v), starting with empty registry; will resync", err)
		go e.watch(0)
		return e, nil
	}
	e.applySnapshot(resp)
	go e.watch(resp.Header.Revision + 1)
	return e, nil
}

func (e *Etcd) key(name, instanceID string) string {
	return e.prefix + "/" + name + "/" + instanceID
}

func (e *Etcd) parseKV(key, value []byte) (ServerInfo, bool) {
	rest, ok := strings.CutPrefix(string(key), e.prefix+"/")
	if !ok {
		return ServerInfo{}, false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 { // 旧格式及异常层级一律忽略
		return ServerInfo{}, false
	}
	if ValidateName(parts[0]) != nil || ValidateInstanceID(parts[1]) != nil {
		return ServerInfo{}, false
	}
	var info ServerInfo
	if err := json.Unmarshal(value, &info); err != nil {
		return ServerInfo{}, false
	}
	if info.Name != "" && info.Name != parts[0] {
		return ServerInfo{}, false
	}
	if info.InstanceID != "" && info.InstanceID != parts[1] {
		return ServerInfo{}, false
	}
	info.Name, info.InstanceID = parts[0], parts[1]
	return info, true
}

func (e *Etcd) applySnapshot(resp *clientv3.GetResponse) {
	next := make(map[string]map[string]ServerInfo)
	for _, kv := range resp.Kvs {
		if info, ok := e.parseKV(kv.Key, kv.Value); ok {
			instances := next[info.Name]
			if instances == nil {
				instances = make(map[string]ServerInfo)
				next[info.Name] = instances
			}
			instances[info.InstanceID] = info
		}
	}
	e.mu.Lock()
	type removedInstance struct{ name, id string }
	var removed []removedInstance
	for name, instances := range e.m {
		for id := range instances {
			if _, alive := next[name][id]; !alive {
				removed = append(removed, removedInstance{name, id})
				delete(e.seen, seenKey(name, id))
			}
		}
	}
	for name, instances := range next {
		for id := range instances {
			key := seenKey(name, id)
			if _, exists := e.seen[key]; !exists {
				e.seen[key] = time.Now()
			}
		}
	}
	e.m = next
	fn := e.onRemove
	e.mu.Unlock()
	if fn != nil {
		for _, item := range removed {
			fn(item.name, item.id)
		}
	}
}

// Register 幂等 upsert：每次授予新 lease 并重写该实例 value。
func (e *Etcd) Register(ctx context.Context, info ServerInfo) error {
	if err := ValidateName(info.Name); err != nil {
		return err
	}
	if err := ValidateInstanceID(info.InstanceID); err != nil {
		return err
	}
	val, err := json.Marshal(info)
	if err != nil {
		return err
	}
	resp, err := e.cli.Grant(ctx, int64(e.ttl))
	if err != nil {
		return err
	}
	_, err = e.cli.Put(ctx, e.key(info.Name, info.InstanceID), string(val), clientv3.WithLease(resp.ID))
	if err == nil {
		e.mu.Lock()
		e.seen[seenKey(info.Name, info.InstanceID)] = time.Now()
		e.mu.Unlock()
	}
	return err
}

func (e *Etcd) Deregister(ctx context.Context, name string) error {
	_, err := e.cli.Delete(ctx, e.prefix+"/"+name+"/", clientv3.WithPrefix())
	return err
}

func (e *Etcd) DeregisterInstance(ctx context.Context, name, instanceID string) error {
	_, err := e.cli.Delete(ctx, e.key(name, instanceID))
	return err
}

func (e *Etcd) Snapshot() map[string][]ServerInfo {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make(map[string][]ServerInfo, len(e.m))
	for name, instances := range e.m {
		list := make([]ServerInfo, 0, len(instances))
		for _, info := range instances {
			list = append(list, info)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].InstanceID < list[j].InstanceID })
		out[name] = list
	}
	return out
}

func (e *Etcd) Exists(name string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.m[name]) > 0
}

func (e *Etcd) InstanceExists(name, instanceID string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ok := e.m[name][instanceID]
	return ok
}

func (e *Etcd) LastSeen(name, instanceID string) (time.Time, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	t, ok := e.seen[seenKey(name, instanceID)]
	return t, ok
}

func (e *Etcd) SetOnRemove(fn func(name, instanceID string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onRemove = fn
}

func (e *Etcd) watch(startRev int64) {
	rev := startRev
	for {
		ch := e.cli.Watch(context.Background(), e.prefix+"/", clientv3.WithPrefix(), clientv3.WithRev(rev))
		for wresp := range ch {
			if err := wresp.Err(); err != nil {
				logx.Errorf("[registry] watch error: %v", err)
				break
			}
			type removedInstance struct{ name, id string }
			var removed []removedInstance
			e.mu.Lock()
			for _, ev := range wresp.Events {
				switch ev.Type {
				case clientv3.EventTypePut:
					info, ok := e.parseKV(ev.Kv.Key, ev.Kv.Value)
					if !ok {
						continue
					}
					instances := e.m[info.Name]
					if instances == nil {
						instances = make(map[string]ServerInfo)
						e.m[info.Name] = instances
					}
					instances[info.InstanceID] = info
					e.seen[seenKey(info.Name, info.InstanceID)] = time.Now()
				case clientv3.EventTypeDelete:
					rest, ok := strings.CutPrefix(string(ev.Kv.Key), e.prefix+"/")
					if !ok {
						continue
					}
					parts := strings.Split(rest, "/")
					if len(parts) != 2 {
						continue
					}
					name, id := parts[0], parts[1]
					if instances := e.m[name]; instances != nil {
						if _, exists := instances[id]; exists {
							removed = append(removed, removedInstance{name, id})
						}
						delete(instances, id)
						if len(instances) == 0 {
							delete(e.m, name)
						}
					}
					delete(e.seen, seenKey(name, id))
					logx.Infof("[registry] mcp instance removed: %s/%s", name, id)
				}
			}
			fn := e.onRemove
			e.mu.Unlock()
			if fn != nil {
				for _, item := range removed {
					fn(item.name, item.id)
				}
			}
			rev = wresp.Header.Revision + 1
		}
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resp, err := e.cli.Get(ctx, e.prefix+"/", clientv3.WithPrefix())
		cancel()
		if err != nil {
			logx.Errorf("[registry] snapshot resync failed: %v", err)
			continue
		}
		e.applySnapshot(resp)
		rev = resp.Header.Revision + 1
	}
}
