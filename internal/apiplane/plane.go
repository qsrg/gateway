// Package apiplane 实现常规 API 面：YAML 路由表「路径前缀 → 静态 upstream 列表」，
// 前缀匹配 + 可选去前缀 + 轮询，配置文件热加载（mtime 轮询 + SIGHUP）。
package apiplane

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zeromicro/go-zero/core/conf"
	"github.com/zeromicro/go-zero/core/logx"

	"gateway/internal/obs"
)

// RouteRule 是一条前缀路由规则。发布后不可变；轮询计数内嵌其中。
type RouteRule struct {
	Prefix      string   `json:"prefix"`
	StripPrefix bool     `json:"stripPrefix,optional"`
	Upstreams   []string `json:"upstreams"`
	next        atomic.Int64
}

type routeFile struct {
	Routes []*RouteRule `json:"routes"`
}

// Plane 是常规 API 面处理器，挂在 go-zero 的 NotFound 位（动态前缀路由）。
type Plane struct {
	file         string
	rules        atomic.Pointer[[]*RouteRule]
	proxyTimeout time.Duration
	modTime      atomic.Int64
	loadedAt     atomic.Int64
	Obs          obs.Store // 调用信息与审计；nil 时跳过
	Instance     string
}

func New(file string, proxyTimeout time.Duration) (*Plane, error) {
	p := &Plane{file: file, proxyTimeout: proxyTimeout}
	if err := p.load(); err != nil {
		return nil, err
	}
	if st, err := os.Stat(file); err == nil {
		p.modTime.Store(st.ModTime().UnixNano())
	}
	return p, nil
}

func (p *Plane) load() error {
	var f routeFile
	if err := conf.Load(p.file, &f); err != nil {
		return err
	}
	seen := make(map[string]bool, len(f.Routes))
	for i, rule := range f.Routes {
		if rule.Prefix == "" || !strings.HasPrefix(rule.Prefix, "/") {
			return fmt.Errorf("route %d: prefix must start with /", i)
		}
		if seen[rule.Prefix] {
			return fmt.Errorf("route %d: duplicate prefix %s", i, rule.Prefix)
		}
		seen[rule.Prefix] = true
		if len(rule.Upstreams) == 0 {
			return fmt.Errorf("route %d (%s): at least one upstream required", i, rule.Prefix)
		}
		for _, u := range rule.Upstreams {
			parsed, err := url.Parse(u)
			if err != nil || parsed.Scheme == "" || parsed.Host == "" {
				return fmt.Errorf("route %d (%s): invalid upstream %q", i, rule.Prefix, u)
			}
		}
	}
	// 最长前缀优先匹配。
	sort.Slice(f.Routes, func(a, b int) bool { return len(f.Routes[a].Prefix) > len(f.Routes[b].Prefix) })
	p.rules.Store(&f.Routes)
	p.loadedAt.Store(time.Now().UnixNano())
	logx.Infof("[apiplane] loaded %d routes from %s", len(f.Routes), p.file)
	return nil
}

// StartWatching 启动热加载：文件 mtime 轮询（2s）+ SIGHUP。
// 解析失败时保留旧配置并记日志。
func (p *Plane) StartWatching() {
	go func() {
		for range time.Tick(2 * time.Second) {
			st, err := os.Stat(p.file)
			if err != nil {
				continue
			}
			mt := st.ModTime().UnixNano()
			if mt != p.modTime.Swap(mt) {
				p.reload()
			}
		}
	}()
	go func() {
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		for range hup {
			if st, err := os.Stat(p.file); err == nil {
				p.modTime.Store(st.ModTime().UnixNano())
			}
			p.reload()
		}
	}()
}

func (p *Plane) reload() {
	err := p.load()
	if p.Obs != nil {
		rec := obs.AuditRecord{
			CreatedAt: time.Now(),
			Instance:  p.Instance,
			Action:    "routes_reload",
			Target:    p.file,
			OK:        err == nil,
		}
		if err != nil {
			rec.Error = err.Error()
		}
		if aerr := p.Obs.Audit(rec); aerr != nil {
			logx.Errorf("[apiplane] audit routes_reload failed: %v", aerr)
		}
	}
	if err != nil {
		logx.Errorf("[apiplane] hot reload failed, keeping old routes: %v", err)
	}
}

// ServeHTTP 实现动态前缀路由。挂在 go-zero NotFound 位：匹配不到任何路由的请求落到这里。
func (p *Plane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rules := *p.rules.Load()
	path := r.URL.Path
	for _, rule := range rules {
		// 前缀按段匹配：/api/user 匹配 /api/user 和 /api/user/...，但不匹配 /api/users。
		if path == rule.Prefix || strings.HasPrefix(path, rule.Prefix+"/") {
			p.proxy(rule, w, r)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"no route matched"}`))
}

func (p *Plane) proxy(rule *RouteRule, w http.ResponseWriter, r *http.Request) {
	idx := int(rule.next.Add(1)) % len(rule.Upstreams)
	target, err := url.Parse(rule.Upstreams[idx])
	if err != nil { // load 时已校验，防御性兜底
		http.Error(w, "bad upstream", http.StatusBadGateway)
		return
	}
	outPath := r.URL.Path
	if rule.StripPrefix {
		outPath = "/" + strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, rule.Prefix), "/")
	}

	// 调用信息采集：statusRecorder 捕获上游响应状态码。
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: 200}
	defer func() {
		if p.Obs != nil {
			p.Obs.RecordCall(obs.CallRecord{
				CreatedAt:  start,
				Instance:   p.Instance,
				Plane:      "api",
				SourceIP:   obs.ClientIP(r),
				Target:     r.URL.Path,
				DurationMS: time.Since(start).Milliseconds(),
				OK:         rec.status < 500,
				Error:      rec.errText,
			})
		}
	}()

	ctx, cancel := context.WithTimeout(r.Context(), p.proxyTimeout)
	defer cancel()

	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = singleJoiningSlash(target.Path, outPath)
			pr.SetXForwarded()
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logx.Errorf("[apiplane] proxy %s -> %s failed: %v", r.URL.Path, target, err)
			rec.errText = err.Error()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream unreachable"}`))
		},
	}
	rp.ServeHTTP(rec, r.WithContext(ctx))
}

// statusRecorder 捕获响应状态码供调用信息使用。
type statusRecorder struct {
	http.ResponseWriter
	status  int
	errText string
	wrote   bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// RouteStatus 是控制台路由表的只读视图。
type RouteStatus struct {
	Routes    []RouteRuleView `json:"routes"`
	File      string          `json:"file"`
	ModTime   time.Time       `json:"modTime"`
	LoadedAt  time.Time       `json:"loadedAt"`
}

type RouteRuleView struct {
	Prefix      string   `json:"prefix"`
	StripPrefix bool     `json:"stripPrefix"`
	Upstreams   []string `json:"upstreams"`
}

// Status 返回当前路由表与热加载状态。
func (p *Plane) Status() RouteStatus {
	rules := *p.rules.Load()
	views := make([]RouteRuleView, 0, len(rules))
	for _, rule := range rules {
		views = append(views, RouteRuleView{
			Prefix:      rule.Prefix,
			StripPrefix: rule.StripPrefix,
			Upstreams:   rule.Upstreams,
		})
	}
	st := RouteStatus{Routes: views, File: p.file, LoadedAt: time.Unix(0, p.loadedAt.Load())}
	if fi, err := os.Stat(p.file); err == nil {
		st.ModTime = fi.ModTime()
	}
	return st
}

// singleJoiningSlash 语义与 httputil 默认拼接一致（MVP 上游一般不带路径）。
func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}
