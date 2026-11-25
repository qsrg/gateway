// Package apireg 是 HTTP 微服务的注册接入包。
// 服务直接写 etcd，不依赖网关进程；协议见 docs/adr/0004-api-auto-discovery.md。
// 不直接使用 go-zero Publisher：go-zero v1.11.0 的 etcd client v3.7 会拒绝 3.5 集群。
package apireg

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	clientv3 "go.etcd.io/etcd/client/v3"

	"gateway/internal/discovery"
)

const defaultTTLSeconds = 10

// Config 描述一个待注册的 HTTP 服务实例。
type Config struct {
	Endpoints  []string // etcd 地址，如 []string{"127.0.0.1:2379"}
	ServiceID  string   // 自动路由服务 ID，如 user-api
	Address    string   // 本实例可路由地址，如 10.0.0.12:8081；不要写 scheme
	Prefix     string   // 可选注册前缀，默认 /api-services，须与网关一致
	TTLSeconds int64    // 可选 lease TTL，默认 10 秒
}

// Registration 是一个已注册实例；服务退出前调用 Close 主动注销。
type Registration struct {
	client  *clientv3.Client
	key     string
	address string
	ttl     int64

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup

	mu       sync.Mutex
	leaseID  clientv3.LeaseID
	closeOne sync.Once
}

// Register 注册并开始自动 KeepAlive。只有实例已准备好接收流量时才应调用。
func Register(cfg Config) (*Registration, error) {
	if len(cfg.Endpoints) == 0 {
		return nil, fmt.Errorf("apireg: at least one etcd endpoint is required")
	}
	if err := discovery.ValidateServiceID(cfg.ServiceID); err != nil {
		return nil, err
	}
	address, ok := discovery.ValidateAddress(cfg.Address)
	if !ok {
		return nil, fmt.Errorf("apireg: invalid address %q, expected host:port without scheme", cfg.Address)
	}
	prefix := cfg.Prefix
	if prefix == "" {
		prefix = "/api-services"
	}
	if cfg.TTLSeconds <= 0 {
		cfg.TTLSeconds = defaultTTLSeconds
	}
	cli, err := clientv3.New(clientv3.Config{Endpoints: cfg.Endpoints, DialTimeout: 5 * time.Second})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Registration{
		client:  cli,
		key:     "/" + strings.Trim(prefix, "/") + "/" + cfg.ServiceID,
		address: address,
		ttl:     cfg.TTLSeconds,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	if err := r.register(); err != nil {
		cancel()
		_ = cli.Close()
		return nil, err
	}
	r.wg.Add(1)
	go r.keepAliveLoop()
	return r, nil
}

// Key 返回本实例的服务注册前缀（实际 key 会再追加 leaseID）。
func (r *Registration) Key() string { return r.key }

// Close 停止续约并撤销注册；进程收到退出信号时应调用。可重复调用。
func (r *Registration) Close() {
	r.closeOne.Do(func() {
		close(r.done)
		r.cancel()
		r.wg.Wait()
		r.mu.Lock()
		leaseID := r.leaseID
		r.mu.Unlock()
		if leaseID != 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = r.client.Revoke(ctx, leaseID)
			cancel()
		}
		_ = r.client.Close()
	})
}

func (r *Registration) register() error {
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	lease, err := r.client.Grant(ctx, r.ttl)
	if err != nil {
		return fmt.Errorf("apireg: grant lease: %w", err)
	}
	key := fmt.Sprintf("%s/%d", r.key, lease.ID)
	if _, err := r.client.Put(ctx, key, r.address, clientv3.WithLease(lease.ID)); err != nil {
		return fmt.Errorf("apireg: put registration: %w", err)
	}
	r.mu.Lock()
	r.leaseID = lease.ID
	r.mu.Unlock()
	return nil
}

// keepAliveLoop 在 KeepAlive 中断时按 1 秒退避重注册，网络恢复后自动回到注册表。
func (r *Registration) keepAliveLoop() {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		leaseID := r.leaseID
		r.mu.Unlock()
		ch, err := r.client.KeepAlive(r.ctx, leaseID)
		if err == nil {
			for range ch { // KeepAlive 通道持续消费；关闭表示需要重注册。
			}
		}
		select {
		case <-r.done:
			return
		default:
		}
		if err != nil {
			logx.Errorf("[apireg] keepalive %s failed: %v", r.key, err)
		}
		select {
		case <-r.done:
			return
		case <-time.After(time.Second):
		}
		if err := r.register(); err != nil {
			logx.Errorf("[apireg] re-register %s failed: %v", r.key, err)
		}
	}
}
