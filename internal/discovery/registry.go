// Package discovery 实现常规 API 微服务的 etcd 注册发现。
// 注册协议见 docs/adr/0004-api-auto-discovery.md：
// key = <prefix>/<serviceID>/<leaseID>，value = host:port。
package discovery

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

var serviceIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func ValidateServiceID(id string) error {
	if !serviceIDRE.MatchString(id) {
		return fmt.Errorf("invalid service id %q: use 1-63 lowercase letters, digits and hyphens", id)
	}
	return nil
}

// Instance 是一个 API 服务实例。
type Instance struct {
	ID       string    `json:"id"`
	Address  string    `json:"address"`
	LastSeen time.Time `json:"lastSeen"`
}

// Service 是一个 API 服务及其当前实例。
type Service struct {
	ID        string     `json:"id"`
	Instances []Instance `json:"instances"`
}

// Registry 维护集群级 API 服务注册表。内存构造用于测试。
type Registry struct {
	cli    *clientv3.Client
	prefix string

	mu       sync.RWMutex
	services map[string]map[string]Instance
}

func NewMemory() *Registry {
	return &Registry{services: make(map[string]map[string]Instance)}
}

// NewEtcd 初始快照失败时以空注册表启动，watch 循环持续重同步。
func NewEtcd(ctx context.Context, cli *clientv3.Client, prefix string) *Registry {
	prefix = "/" + strings.Trim(prefix, "/")
	d := &Registry{cli: cli, prefix: prefix, services: make(map[string]map[string]Instance)}
	resp, err := cli.Get(ctx, prefix+"/", clientv3.WithPrefix())
	if err != nil {
		logx.Errorf("[discovery] initial snapshot failed (%v), starting empty; will resync", err)
		go d.watch(0)
		return d
	}
	d.replaceSnapshot(resp.Kvs)
	go d.watch(resp.Header.Revision + 1)
	return d
}

// Set 设置测试用实例；生产数据只能来自 etcd watch。
func (d *Registry) Set(service string, instances []Instance) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := make(map[string]Instance, len(instances))
	for _, inst := range instances {
		m[inst.ID] = inst
	}
	d.services[service] = m
}

// Resolve 返回服务的可路由 origin 列表（稳定排序，供轮询使用）。
func (d *Registry) Resolve(service, scheme string) []string {
	d.mu.RLock()
	m := d.services[service]
	out := make([]string, 0, len(m))
	for _, inst := range m {
		out = append(out, scheme+"://"+inst.Address)
	}
	d.mu.RUnlock()
	sort.Strings(out)
	return out
}

// Services 返回所有当前有注册实例的服务，按服务 ID 排序。
func (d *Registry) Services() []Service {
	d.mu.RLock()
	out := make([]Service, 0, len(d.services))
	for id, m := range d.services {
		instances := make([]Instance, 0, len(m))
		for _, inst := range m {
			instances = append(instances, inst)
		}
		sort.Slice(instances, func(i, j int) bool { return instances[i].ID < instances[j].ID })
		out = append(out, Service{ID: id, Instances: instances})
	}
	d.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// parseKey 要求 key 恰好是 <prefix>/<serviceID>/<instanceID> 三段结构。
func (d *Registry) parseKey(key string) (serviceID, instanceID string, ok bool) {
	rest, found := strings.CutPrefix(key, d.prefix+"/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	if err := ValidateServiceID(parts[0]); err != nil {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// ValidateAddress 校验注册地址：仅接受 host:port，不带 scheme、路径或用户信息。
func ValidateAddress(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.Contains(value, "://") || strings.ContainsAny(value, "/?#@") {
		return "", false
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" || port == "" {
		return "", false
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return "", false
	}
	parsed, err := url.Parse("http://" + value)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" {
		return "", false
	}
	return value, true
}

func (d *Registry) applyEvent(ev *clientv3.Event) {
	serviceID, instanceID, ok := d.parseKey(string(ev.Kv.Key))
	if !ok {
		logx.Errorf("[discovery] ignore invalid registration key %q", ev.Kv.Key)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch ev.Type {
	case clientv3.EventTypePut:
		address, valid := ValidateAddress(string(ev.Kv.Value))
		if !valid {
			logx.Errorf("[discovery] ignore invalid address for %s/%s: %q", serviceID, instanceID, ev.Kv.Value)
			if m := d.services[serviceID]; m != nil {
				delete(m, instanceID)
				if len(m) == 0 {
					delete(d.services, serviceID)
				}
			}
			return
		}
		m := d.services[serviceID]
		if m == nil {
			m = make(map[string]Instance)
			d.services[serviceID] = m
		}
		lastSeen := time.Now()
		if old, exists := m[instanceID]; exists {
			lastSeen = old.LastSeen
			if old.Address != address {
				lastSeen = time.Now()
			}
		}
		m[instanceID] = Instance{ID: instanceID, Address: address, LastSeen: lastSeen}
	case clientv3.EventTypeDelete:
		if m := d.services[serviceID]; m != nil {
			delete(m, instanceID)
			if len(m) == 0 {
				delete(d.services, serviceID)
			}
		}
		logx.Infof("[discovery] api instance removed: %s/%s", serviceID, instanceID)
	}
}

func (d *Registry) replaceSnapshot(kvs []*mvccpb.KeyValue) {
	next := make(map[string]map[string]Instance)
	for _, kv := range kvs {
		serviceID, instanceID, ok := d.parseKey(string(kv.Key))
		if !ok {
			logx.Errorf("[discovery] ignore invalid registration key %q", kv.Key)
			continue
		}
		address, valid := ValidateAddress(string(kv.Value))
		if !valid {
			logx.Errorf("[discovery] ignore invalid address for %s/%s: %q", serviceID, instanceID, kv.Value)
			continue
		}
		m := next[serviceID]
		if m == nil {
			m = make(map[string]Instance)
			next[serviceID] = m
		}
		m[instanceID] = Instance{ID: instanceID, Address: address, LastSeen: time.Now()}
	}
	d.mu.Lock()
	// 已存在实例保留本实例观察到的首次注册时间。
	for serviceID, m := range next {
		for instanceID, inst := range m {
			if old := d.services[serviceID][instanceID]; old.Address == inst.Address {
				inst.LastSeen = old.LastSeen
				m[instanceID] = inst
			}
		}
	}
	d.services = next
	d.mu.Unlock()
}

// watch 持续监听；断开后退避并用快照重同步，避免遗漏压缩或离线期间的变更。
func (d *Registry) watch(startRev int64) {
	rev := startRev
	for {
		ch := d.cli.Watch(context.Background(), d.prefix+"/", clientv3.WithPrefix(), clientv3.WithRev(rev))
		for wresp := range ch {
			if err := wresp.Err(); err != nil {
				logx.Errorf("[discovery] watch error: %v", err)
				break
			}
			for _, ev := range wresp.Events {
				d.applyEvent(ev)
			}
			rev = wresp.Header.Revision + 1
		}
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resp, err := d.cli.Get(ctx, d.prefix+"/", clientv3.WithPrefix())
		cancel()
		if err != nil {
			logx.Errorf("[discovery] snapshot resync failed: %v", err)
			continue
		}
		d.replaceSnapshot(resp.Kvs)
		rev = resp.Header.Revision + 1
	}
}
