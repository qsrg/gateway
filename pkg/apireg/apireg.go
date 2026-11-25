// Package apireg 是 HTTP 微服务的低依赖注册接入包。
// 服务直接写 etcd，不依赖网关进程或 go-zero；协议见 docs/adr/0004-api-auto-discovery.md。
package apireg

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

const defaultTTLSeconds = 10

var serviceIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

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
	key     string // 服务前缀
	address string
	ttl     int64

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup

	registerMu sync.Mutex
	mu         sync.Mutex
	leaseID    clientv3.LeaseID
	fullKey    string
	closeOnce  sync.Once
}

// Register 注册并开始自动 KeepAlive。只有实例已准备好接收流量时才应调用。
func Register(cfg Config) (*Registration, error) {
	if len(cfg.Endpoints) == 0 {
		return nil, fmt.Errorf("apireg: at least one etcd endpoint is required")
	}
	if !serviceIDRE.MatchString(cfg.ServiceID) {
		return nil, fmt.Errorf("apireg: invalid service id %q", cfg.ServiceID)
	}
	address, ok := validateAddress(cfg.Address)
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
	r.closeOnce.Do(func() {
		close(r.done)
		r.cancel()
		r.wg.Wait()
		r.mu.Lock()
		leaseID := r.leaseID
		r.mu.Unlock()
		revokeLease(r.client, leaseID)
		_ = r.client.Close()
	})
}

// register 发布新 lease，并在成功后撤销旧 lease，避免同一实例在 TTL 内重复参与轮询。
func (r *Registration) register() error {
	r.registerMu.Lock()
	defer r.registerMu.Unlock()

	r.mu.Lock()
	oldLease := r.leaseID
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	lease, err := r.client.Grant(ctx, r.ttl)
	if err != nil {
		return fmt.Errorf("apireg: grant lease: %w", err)
	}
	fullKey := fmt.Sprintf("%s/%d", r.key, lease.ID)
	if _, err := r.client.Put(ctx, fullKey, r.address, clientv3.WithLease(lease.ID)); err != nil {
		revokeLease(r.client, lease.ID)
		return fmt.Errorf("apireg: put registration: %w", err)
	}
	r.mu.Lock()
	r.leaseID = lease.ID
	r.fullKey = fullKey
	r.mu.Unlock()
	if oldLease != 0 && oldLease != lease.ID {
		revokeLease(r.client, oldLease)
	}
	return nil
}

// keepAliveLoop 同时监听续约通道和自身注册 key：
// 连接中断时重注册；key 被外部删除但 lease 仍有效时立即重新 Put。
func (r *Registration) keepAliveLoop() {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		leaseID, fullKey := r.leaseID, r.fullKey
		r.mu.Unlock()
		attemptCtx, cancelAttempt := context.WithCancel(r.ctx)
		keepAlive, err := r.client.KeepAlive(attemptCtx, leaseID)
		if err == nil {
			watch := r.client.Watch(attemptCtx, fullKey, clientv3.WithFilterPut())
		watchLoop:
			for {
				select {
				case _, ok := <-keepAlive:
					if !ok {
						break watchLoop
					}
				case wresp, ok := <-watch:
					if !ok || wresp.Err() != nil {
						break watchLoop
					}
					for _, ev := range wresp.Events {
						if ev.Type != clientv3.EventTypeDelete {
							continue
						}
						putCtx, cancelPut := context.WithTimeout(r.ctx, 5*time.Second)
						_, putErr := r.client.Put(putCtx, fullKey, r.address, clientv3.WithLease(leaseID))
						cancelPut()
						if putErr != nil {
							log.Printf("[apireg] restore deleted key %s failed: %v", fullKey, putErr)
							break watchLoop
						}
						log.Printf("[apireg] restored deleted registration key %s", fullKey)
					}
				case <-r.done:
					cancelAttempt()
					return
				}
			}
		}
		cancelAttempt()
		if err != nil {
			log.Printf("[apireg] keepalive %s failed: %v", r.key, err)
		}
		select {
		case <-r.done:
			return
		case <-time.After(time.Second):
		}
		if err := r.register(); err != nil {
			log.Printf("[apireg] re-register %s failed: %v", r.key, err)
		}
	}
}

func revokeLease(client *clientv3.Client, leaseID clientv3.LeaseID) {
	if leaseID == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_, _ = client.Revoke(ctx, leaseID)
	cancel()
}

// validateAddress 只接受可作为 URL authority 的 host:port。
func validateAddress(value string) (string, bool) {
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
