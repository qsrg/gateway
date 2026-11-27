// Package sessiondir 提供 MCP 会话的 etcd 全局只读目录。
// 目录只保存元数据；ClientSession 和网络连接仍属于 owner 网关进程。
package sessiondir

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Entry 是一个会话的目录元数据。
type Entry struct {
	ID            string    `json:"id"`
	OwnerInstance string    `json:"ownerInstance"`
	Scope         string    `json:"scope"`
	CreatedAt     time.Time `json:"createdAt"`
	LastActive    time.Time `json:"lastActive"`
	Upstreams     int       `json:"upstreams"`
}

type Directory struct {
	cli      *clientv3.Client
	prefix   string
	instance string
	ttl      int64

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.RWMutex
	local   map[string]Entry // 本实例当前应发布的会话
	entries map[string]Entry // 全局目录镜像
	leaseID clientv3.LeaseID
	closed  bool
}

// New 创建目录并启动 lease/watch；etcd 暂不可用时后台恢复。
func New(ctx context.Context, cli *clientv3.Client, prefix, instance string, ttlSeconds int64) *Directory {
	if ttlSeconds <= 0 {
		ttlSeconds = 30
	}
	prefix = "/" + strings.Trim(prefix, "/")
	// 入参 ctx 只用于启动快照；目录 lease/watch 使用独立生命周期，不能随启动调用取消。
	lifecycleCtx, cancel := context.WithCancel(context.Background())
	d := &Directory{
		cli: cli, prefix: prefix, instance: instance, ttl: ttlSeconds,
		ctx: lifecycleCtx, cancel: cancel,
		local: make(map[string]Entry), entries: make(map[string]Entry),
	}
	if resp, err := cli.Get(ctx, prefix+"/", clientv3.WithPrefix()); err == nil {
		d.replaceSnapshot(resp.Kvs)
		go d.watchLoop(resp.Header.Revision + 1)
	} else {
		logx.Errorf("[sessiondir] initial snapshot failed: %v; will resync", err)
		go d.watchLoop(0)
	}
	d.wg.Add(1)
	go d.leaseLoop()
	return d
}

// Publish 创建或低频更新一条目录记录；不会随每次 MCP 调用执行。
func (d *Directory) Publish(entry Entry) {
	if entry.ID == "" {
		return
	}
	entry.OwnerInstance = d.instance
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.local[entry.ID] = entry
	leaseID := d.leaseID
	d.mu.Unlock()
	d.put(entry, leaseID)
}

// Unpublish 删除目录记录。即使删除失败，本地会话关闭也不回滚。
func (d *Directory) Unpublish(sessionID string) {
	d.mu.Lock()
	delete(d.local, sessionID)
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := d.cli.Delete(ctx, d.key(d.instance, sessionID)); err != nil {
		logx.Errorf("[sessiondir] delete %s failed: %v", sessionID, err)
	}
}

// List 返回全局目录镜像，按创建时间倒序。
func (d *Directory) List() []Entry {
	d.mu.RLock()
	out := make([]Entry, 0, len(d.entries))
	for _, entry := range d.entries {
		out = append(out, entry)
	}
	d.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// Close 撤销实例 lease；共享 etcd client 由调用方管理。
func (d *Directory) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	leaseID := d.leaseID
	d.mu.Unlock()
	d.cancel()
	d.wg.Wait()
	if leaseID != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = d.cli.Revoke(ctx, leaseID)
		cancel()
	}
}

func (d *Directory) key(instanceID, sessionID string) string {
	return d.prefix + "/" + instanceID + "/" + sessionID
}

func (d *Directory) put(entry Entry, leaseID clientv3.LeaseID) {
	if leaseID == 0 {
		return // 实例 lease 尚未建立；grant 成功后会发布 local 全集
	}
	value, err := json.Marshal(entry)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := d.cli.Put(ctx, d.key(d.instance, entry.ID), string(value), clientv3.WithLease(leaseID)); err != nil {
		logx.Errorf("[sessiondir] publish %s failed: %v", entry.ID, err)
	}
}

func (d *Directory) leaseLoop() {
	defer d.wg.Done()
	for {
		ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
		lease, err := d.cli.Grant(ctx, d.ttl)
		cancel()
		if err == nil {
			d.mu.Lock()
			d.leaseID = lease.ID
			local := make([]Entry, 0, len(d.local))
			for _, entry := range d.local {
				local = append(local, entry)
			}
			d.mu.Unlock()
			for _, entry := range local {
				d.put(entry, lease.ID)
			}
			ch, err := d.cli.KeepAlive(d.ctx, lease.ID)
			if err == nil {
				for range ch {
				}
			}
			d.mu.Lock()
			d.leaseID = 0
			d.mu.Unlock()
		}
		select {
		case <-d.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (d *Directory) watchLoop(startRev int64) {
	rev := startRev
	for {
		ch := d.cli.Watch(d.ctx, d.prefix+"/", clientv3.WithPrefix(), clientv3.WithRev(rev))
		for wresp := range ch {
			if wresp.Err() != nil {
				break
			}
			for _, ev := range wresp.Events {
				d.applyEvent(ev)
			}
			rev = wresp.Header.Revision + 1
		}
		if d.ctx.Err() != nil {
			return
		}
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
		resp, err := d.cli.Get(ctx, d.prefix+"/", clientv3.WithPrefix())
		cancel()
		if err != nil {
			continue
		}
		d.replaceSnapshot(resp.Kvs)
		rev = resp.Header.Revision + 1
	}
}

func (d *Directory) parseKey(key string) (entryKey, sessionID string, ok bool) {
	rest, found := strings.CutPrefix(key, d.prefix+"/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0] + "\x00" + parts[1], parts[1], true
}

func (d *Directory) applyEvent(ev *clientv3.Event) {
	entryKey, sessionID, ok := d.parseKey(string(ev.Kv.Key))
	if !ok {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch ev.Type {
	case clientv3.EventTypePut:
		var entry Entry
		if json.Unmarshal(ev.Kv.Value, &entry) != nil || entry.ID != sessionID {
			return
		}
		d.entries[entryKey] = entry
	case clientv3.EventTypeDelete:
		delete(d.entries, entryKey)
	}
}

func (d *Directory) replaceSnapshot(kvs []*mvccpb.KeyValue) {
	next := make(map[string]Entry, len(kvs))
	for _, kv := range kvs {
		entryKey, sessionID, ok := d.parseKey(string(kv.Key))
		if !ok {
			continue
		}
		var entry Entry
		if json.Unmarshal(kv.Value, &entry) != nil || entry.ID != sessionID {
			continue
		}
		next[entryKey] = entry
	}
	d.mu.Lock()
	d.entries = next
	d.mu.Unlock()
}
