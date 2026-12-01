package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/conf"
	"github.com/zeromicro/go-zero/core/logx"
	"github.com/zeromicro/go-zero/rest"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/qsrg/gateway/internal/apiplane"
	"github.com/qsrg/gateway/internal/config"
	"github.com/qsrg/gateway/internal/console"
	"github.com/qsrg/gateway/internal/discovery"
	"github.com/qsrg/gateway/internal/mcpplane"
	"github.com/qsrg/gateway/internal/obs"
	"github.com/qsrg/gateway/internal/registry"
	"github.com/qsrg/gateway/internal/sessiondir"
)

const version = "0.4.1"

var configFile = flag.String("f", "etc/gateway.yaml", "the config file")

func main() {
	flag.Parse()

	var c config.Config
	conf.MustLoad(*configFile, &c)
	c.SetDefaults()
	if c.APIUpstreamScheme != "http" && c.APIUpstreamScheme != "https" {
		panic(fmt.Errorf("apiUpstreamScheme must be http or https, got %q", c.APIUpstreamScheme))
	}

	instance := fmt.Sprintf("%s:%d", hostname(), c.Port)

	// 观测存储：未配置 MySQL 时降级为空实现（采集丢弃，查询 503）。
	var store obs.Store = obs.Nop{}
	if c.MySQLDSN != "" {
		mysqlStore, err := obs.NewMySQL(c.MySQLDSN, c.RetentionDays)
		if err != nil {
			panic(fmt.Errorf("mysql store: %w", err))
		}
		store = mysqlStore
		defer mysqlStore.Close()
		logx.Infof("[obs] mysql storage enabled, retention %d days", c.RetentionDays)
	}

	etcdCli, err := clientv3.New(clientv3.Config{
		Endpoints:   c.Etcd.Endpoints,
		DialTimeout: 5 * time.Second,
	})
	if err != nil {
		panic(err)
	}
	defer etcdCli.Close()

	ctx := context.Background()
	// MCP 与 API 初始快照都设置上限：etcd 停机时先以空注册表启动，后台持续重同步。
	registryCtx, cancelRegistry := context.WithTimeout(ctx, 5*time.Second)
	reg, err := registry.NewEtcd(registryCtx, etcdCli, c.Etcd.Prefix, c.LeaseTTL)
	cancelRegistry()
	if err != nil {
		panic(err)
	}
	// 常规 API 服务发现：独立前缀，微服务直写 etcd（ADR-0004）。
	discoveryCtx, cancelDiscovery := context.WithTimeout(ctx, 5*time.Second)
	apiDiscovery := discovery.NewEtcd(discoveryCtx, etcdCli, c.APIRegistryPrefix)
	cancelDiscovery()

	mgr := &mcpplane.UpstreamManager{
		ConnectTimeout: time.Duration(c.Timeouts.ConnectSec) * time.Second,
		ClientVersion:  version,
	}
	plane := mcpplane.New(reg, mgr, version,
		time.Duration(c.Timeouts.ToolsListMs)*time.Millisecond,
		time.Duration(c.Timeouts.ToolsCallS)*time.Second,
		int64(c.MaxBodyMB)<<20,
	)
	plane.Obs = store
	plane.Instance = instance
	// 摘除实例时只清理绑定该实例的上游会话。
	reg.SetOnRemove(plane.Store.CloseUpstreamInstance)
	// A3：下游会话 idle 过期清扫（默认 30min）。
	plane.Store.StartSweeper(time.Duration(c.SessionIdleMin)*time.Minute, time.Minute)
	// A4：优雅停机时回收全部会话。
	defer plane.Store.CloseAll()

	// 全局会话目录：仅元数据入 etcd，连接仍归 owner 实例。
	dirCtx, cancelDir := context.WithTimeout(ctx, 5*time.Second)
	sessionDirectory := sessiondir.New(dirCtx, etcdCli, "/mcp-gateway/session-directory", instance, 30)
	cancelDir()
	defer sessionDirectory.Close()
	plane.Store.SetHooks(mcpplane.SessionHooks{
		OnCreate: func(v mcpplane.SessionView) {
			sessionDirectory.Publish(sessiondir.Entry{ID: v.ID, Scope: v.Scope, CreatedAt: v.CreatedAt, LastActive: v.LastActive, Upstreams: v.Upstreams})
		},
		OnUpdate: func(v mcpplane.SessionView) {
			sessionDirectory.Publish(sessiondir.Entry{ID: v.ID, Scope: v.Scope, CreatedAt: v.CreatedAt, LastActive: v.LastActive, Upstreams: v.Upstreams})
		},
		OnDelete: sessionDirectory.Unpublish,
	})

	admin := mcpplane.NewAdmin(reg, mgr, c.RegisterToken, 5*time.Second)
	admin.Obs = store
	admin.Instance = instance
	admin.Sessions = plane.Store

	api, err := apiplane.New(c.RoutesFile, time.Duration(c.Timeouts.ApiProxySec)*time.Second)
	if err != nil {
		panic(err)
	}
	api.Obs = store
	api.Instance = instance
	api.Discovery = apiDiscovery
	api.AutoPrefix = c.APIRoutePrefix
	api.UpstreamScheme = c.APIUpstreamScheme
	api.StartWatching()

	consoleAPI := &console.API{
		Reg:       reg,
		Mgr:       mgr,
		Admin:     admin,
		Sessions:  plane.Store,
		Store:     store,
		APIPlane:  api,
		Discovery: apiDiscovery,
		Directory: sessionDirectory,
		Instance:  instance,
		Version:   version,
		StartedAt: time.Now(),
		LogDir:    c.Log.Path,
	}

	// NotFound 位按前缀分发：控制台静态页面前缀优先，其余走常规 API 面。
	staticHandler := console.StaticHandler()
	notFound := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_console" || strings.HasPrefix(r.URL.Path, "/_console/") {
			staticHandler.ServeHTTP(w, r)
			return
		}
		api.ServeHTTP(w, r)
	})

	server := rest.MustNewServer(c.RestConf, rest.WithNotFoundHandler(notFound))
	server.AddRoutes(plane.Routes())
	server.AddRoutes(admin.AdminRoutes())
	server.AddRoutes(consoleAPI.Routes())
	server.AddRoute(rest.Route{Method: http.MethodGet, Path: "/healthz", Handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}})

	defer server.Stop()
	server.Start()
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}
