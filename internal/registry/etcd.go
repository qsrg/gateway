package registry

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/zeromicro/go-zero/core/logx"
)

// Etcd 是基于 etcd 的注册表实现：
// key = prefix + "/" + name，value = ServerInfo JSON，注册/心跳时挂新 lease。
// 网关通过 watch 前缀维护内存快照；lease 到期 → key 消失 → watch 收到 DELETE → 自动摘除。
type Etcd struct {
	cli    *clientv3.Client
	prefix string
	ttl    int

	mu       sync.RWMutex
	m        map[string]ServerInfo
	seen     map[string]time.Time
	onRemove func(name string)
}

func NewEtcd(ctx context.Context, cli *clientv3.Client, prefix string, ttl int) (*Etcd, error) {
	e := &Etcd{
		cli:    cli,
		prefix: prefix,
		ttl:    ttl,
		m:      make(map[string]ServerInfo),
		seen:   make(map[string]time.Time),
	}
	resp, err := cli.Get(ctx, prefix, clientv3.WithPrefix())
	if err != nil {
		// A5：etcd 暂时不可用不再 panic——空注册表启动，watch 循环会持续重同步，
		// etcd 恢复后自动进入正常服务。
		logx.Errorf("[registry] initial snapshot failed (%v), starting with empty registry; will resync", err)
		go e.watch(0)
		return e, nil
	}
	e.applySnapshot(resp)
	go e.watch(resp.Header.Revision + 1)
	return e, nil
}

func (e *Etcd) key(name string) string {
	return e.prefix + "/" + name
}

func (e *Etcd) applySnapshot(resp *clientv3.GetResponse) {
	m := make(map[string]ServerInfo, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		if info, ok := parseKV(kv.Key, kv.Value); ok {
			m[info.Name] = info
		}
	}
	e.mu.Lock()
	var removed []string
	for name := range e.m {
		if _, alive := m[name]; !alive {
			removed = append(removed, name)
		}
	}
	for name := range e.seen {
		if _, alive := m[name]; !alive {
			delete(e.seen, name)
		}
	}
	e.m = m
	fn := e.onRemove
	e.mu.Unlock()
	// 评审 #2：watch 断线重同步时消失的 server 同样触发清理回调。
	if fn != nil {
		for _, name := range removed {
			fn(name)
		}
	}
}

func parseKV(key, value []byte) (ServerInfo, bool) {
	_ = key // name 以 value 内的 ServerInfo.Name 为准
	var info ServerInfo
	if err := json.Unmarshal(value, &info); err != nil {
		return ServerInfo{}, false
	}
	return info, true
}

// Register 幂等 upsert：每次授予新 lease 并重写 value（心跳语义相同）。
func (e *Etcd) Register(ctx context.Context, info ServerInfo) error {
	val, err := json.Marshal(info)
	if err != nil {
		return err
	}
	resp, err := e.cli.Grant(ctx, int64(e.ttl))
	if err != nil {
		return err
	}
	_, err = e.cli.Put(ctx, e.key(info.Name), string(val), clientv3.WithLease(resp.ID))
	if err == nil {
		e.mu.Lock()
		e.seen[info.Name] = time.Now()
		e.mu.Unlock()
	}
	return err
}

func (e *Etcd) Deregister(ctx context.Context, name string) error {
	_, err := e.cli.Delete(ctx, e.key(name))
	return err
}

func (e *Etcd) Snapshot() map[string]ServerInfo {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make(map[string]ServerInfo, len(e.m))
	for k, v := range e.m {
		out[k] = v
	}
	return out
}

func (e *Etcd) Exists(name string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ok := e.m[name]
	return ok
}

func (e *Etcd) LastSeen(name string) (time.Time, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	t, ok := e.seen[name]
	return t, ok
}

func (e *Etcd) SetOnRemove(fn func(name string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onRemove = fn
}

// watch 持续监听前缀；通道断开（etcd 故障/压缩）后重做快照并续 watch。
func (e *Etcd) watch(startRev int64) {
	rev := startRev
	for {
		ch := e.cli.Watch(context.Background(), e.prefix, clientv3.WithPrefix(), clientv3.WithRev(rev))
		for wresp := range ch {
			if err := wresp.Err(); err != nil {
				logx.Errorf("[registry] watch error: %v", err)
				break
			}
			e.mu.Lock()
			var removed []string
			for _, ev := range wresp.Events {
				name := strings.TrimPrefix(string(ev.Kv.Key), e.prefix+"/")
				switch ev.Type {
				case clientv3.EventTypePut:
					var info ServerInfo
					if err := json.Unmarshal(ev.Kv.Value, &info); err != nil {
						logx.Errorf("[registry] bad value for %s: %v", name, err)
						continue
					}
					e.m[name] = info
					e.seen[name] = time.Now()
				case clientv3.EventTypeDelete:
					delete(e.m, name)
					delete(e.seen, name)
					removed = append(removed, name)
					logx.Infof("[registry] mcp server removed: %s", name)
				}
			}
			fn := e.onRemove
			e.mu.Unlock()
			// A2：通知会话层清理被移除 server 的存量上游连接（注销与 lease 到期都走这里）。
			if fn != nil {
				for _, name := range removed {
					fn(name)
				}
			}
			rev = wresp.Header.Revision + 1
		}
		// watch 断开：退避后重做快照，避免丢失变更或 watch 已压缩的 revision。
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resp, err := e.cli.Get(ctx, e.prefix, clientv3.WithPrefix())
		cancel()
		if err != nil {
			logx.Errorf("[registry] snapshot resync failed: %v", err)
			continue
		}
		e.applySnapshot(resp)
		rev = resp.Header.Revision + 1
	}
}
