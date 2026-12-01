// Package apiplane 实现常规 API 面：显式路由 + 统一前缀自动发现路由。
// 注册发现见 docs/adr/0004-api-auto-discovery.md。
package apiplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zeromicro/go-zero/core/conf"
	"github.com/zeromicro/go-zero/core/logx"

	"github.com/qsrg/gateway/internal/discovery"
	"github.com/qsrg/gateway/internal/obs"
)

// RouteRule 是一条显式前缀路由。Service 与 Upstreams 必须且只能配置一个。
type RouteRule struct {
	Prefix      string   `json:"prefix"`
	StripPrefix bool     `json:"stripPrefix,optional"`
	Service     string   `json:"service,optional"`
	Upstreams   []string `json:"upstreams,optional"`
}

type routeFile struct {
	Routes []*RouteRule `json:"routes"`
}

// Plane 是常规 API 面处理器，挂在 go-zero 的 NotFound 位。
type Plane struct {
	file         string
	rules        atomic.Pointer[[]*RouteRule]
	proxyTimeout time.Duration
	modTime      atomic.Int64
	loadedAt     atomic.Int64
	counters     sync.Map // 路由/服务轮询游标：map[string]*atomic.Int64

	Discovery      *discovery.Registry
	AutoPrefix     string // 默认 /api
	UpstreamScheme string // 默认 http
	Obs            obs.Store
	Instance       string
}

func New(file string, proxyTimeout time.Duration) (*Plane, error) {
	p := &Plane{
		file:           file,
		proxyTimeout:   proxyTimeout,
		AutoPrefix:     "/api",
		UpstreamScheme: "http",
	}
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
		rule.Prefix = "/" + strings.Trim(rule.Prefix, "/")
		if seen[rule.Prefix] {
			return fmt.Errorf("route %d: duplicate prefix %s", i, rule.Prefix)
		}
		seen[rule.Prefix] = true
		if (rule.Service == "") == (len(rule.Upstreams) == 0) {
			return fmt.Errorf("route %d (%s): exactly one of service/upstreams is required", i, rule.Prefix)
		}
		if rule.Service != "" {
			if err := discovery.ValidateServiceID(rule.Service); err != nil {
				return fmt.Errorf("route %d (%s): %w", i, rule.Prefix, err)
			}
		}
		for _, u := range rule.Upstreams {
			parsed, err := url.Parse(u)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return fmt.Errorf("route %d (%s): invalid upstream %q", i, rule.Prefix, u)
			}
		}
	}
	sort.Slice(f.Routes, func(a, b int) bool { return len(f.Routes[a].Prefix) > len(f.Routes[b].Prefix) })
	p.rules.Store(&f.Routes)
	p.loadedAt.Store(time.Now().UnixNano())
	logx.Infof("[apiplane] loaded %d routes from %s", len(f.Routes), p.file)
	return nil
}

// StartWatching 启动热加载：文件 mtime 轮询（2s）+ SIGHUP。解析失败保留旧配置。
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

// ServeHTTP 先匹配显式路由，再尝试 /api/<服务ID>/... 自动发现路由。
func (p *Plane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	for _, rule := range *p.rules.Load() {
		if matchesPrefix(path, rule.Prefix) {
			outPath := path
			if rule.StripPrefix {
				outPath = "/" + strings.TrimPrefix(strings.TrimPrefix(path, rule.Prefix), "/")
			}
			var targets []string
			rrKey := "route:" + rule.Prefix
			if rule.Service != "" {
				targets = p.resolve(rule.Service)
			} else {
				targets = append([]string(nil), rule.Upstreams...)
			}
			p.proxy(w, r, targets, outPath, rrKey)
			return
		}
	}

	service, outPath, ok := p.parseAutoRoute(path)
	if !ok {
		writeProxyError(w, http.StatusNotFound, "no route matched")
		return
	}
	p.proxy(w, r, p.resolve(service), outPath, "auto:"+service)
}

func matchesPrefix(path, prefix string) bool {
	if prefix == "/" {
		return true
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func (p *Plane) resolve(service string) []string {
	if p.Discovery == nil {
		return nil
	}
	return p.Discovery.Resolve(service, p.UpstreamScheme)
}

func (p *Plane) parseAutoRoute(path string) (service, outPath string, ok bool) {
	prefix := "/" + strings.Trim(p.AutoPrefix, "/")
	if path != prefix && !strings.HasPrefix(path, prefix+"/") {
		return "", "", false
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(path, prefix), "/")
	if rest == "" {
		return "", "", false
	}
	parts := strings.SplitN(rest, "/", 2)
	if discovery.ValidateServiceID(parts[0]) != nil {
		return "", "", false
	}
	outPath = "/"
	if len(parts) == 2 && parts[1] != "" {
		outPath += parts[1]
	}
	return parts[0], outPath, true
}

func (p *Plane) nextIndex(key string, n int) int {
	value, _ := p.counters.LoadOrStore(key, new(atomic.Int64))
	counter := value.(*atomic.Int64)
	return int(counter.Add(1)) % n
}

func (p *Plane) proxy(w http.ResponseWriter, r *http.Request, targets []string, outPath, rrKey string) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	defer func() {
		if p.Obs != nil {
			p.Obs.RecordCall(obs.CallRecord{
				CreatedAt:        start,
				Instance:         p.Instance,
				Plane:            "api",
				SourceIP:         obs.ClientIP(r),
				Target:           r.URL.Path,
				DurationMS:       time.Since(start).Milliseconds(),
				OK:               rec.status < 500,
				Error:            rec.errText,
				Attempts:         rec.attempts,
				UpstreamInstance: rec.upstreamInstance,
			})
		}
	}()

	if len(targets) == 0 {
		rec.errText = "no healthy upstream instance"
		rec.WriteHeader(http.StatusServiceUnavailable)
		_, _ = rec.Write([]byte(`{"error":"no healthy upstream instance"}`))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), p.proxyTimeout)
	defer cancel()
	base := p.nextIndex(rrKey, len(targets))
	p.attempt(ctx, rec, r, targets, outPath, base, 0, "")
}

// attempt 执行一次转发。仅幂等无体请求在建连失败时换实例重试一次（ADR-0004）。
func (p *Plane) attempt(ctx context.Context, rec *statusRecorder, r *http.Request, targets []string,
	outPath string, base, attemptNo int, firstErr string) {
	rec.attempts = attemptNo + 1
	target, err := url.Parse(targets[(base+attemptNo)%len(targets)])
	if err != nil {
		rec.errText = err.Error()
		rec.WriteHeader(http.StatusBadGateway)
		return
	}
	rec.upstreamInstance = target.Host

	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = singleJoiningSlash(target.Path, outPath)
			pr.SetXForwarded()
		},
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, proxyErr error) {
			logx.Errorf("[apiplane] proxy %s -> %s failed (attempt %d): %v", r.URL.Path, target, attemptNo+1, proxyErr)
			if attemptNo == 0 && canRetry(r, proxyErr, len(targets)) {
				p.attempt(ctx, rec, r, targets, outPath, base, 1, proxyErr.Error())
				return
			}
			rec.errText = proxyErr.Error()
			if firstErr != "" {
				rec.errText = "first: " + firstErr + "; final: " + proxyErr.Error()
			}
			rec.WriteHeader(http.StatusBadGateway)
			_, _ = rec.Write([]byte(`{"error":"upstream unreachable"}`))
		},
	}
	rp.ServeHTTP(rec, r.WithContext(ctx))
	if firstErr != "" && rec.errText == "" {
		// 重试成功也保留首次失败原因，调用信息中 OK=true + Error 非空表示「重试后成功」。
		rec.errText = "first attempt: " + firstErr
	}
}

func canRetry(r *http.Request, err error, targetCount int) bool {
	if targetCount < 2 || r.ContentLength != 0 || r.Context().Err() != nil {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func writeProxyError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, msg)
}

// statusRecorder 捕获响应状态码和尝试次数供调用信息使用。
type statusRecorder struct {
	http.ResponseWriter
	status           int
	errText          string
	attempts         int
	upstreamInstance string
	wrote            bool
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
	Routes     []RouteRuleView `json:"routes"`
	File       string          `json:"file"`
	ModTime    time.Time       `json:"modTime"`
	LoadedAt   time.Time       `json:"loadedAt"`
	AutoPrefix string          `json:"autoPrefix"`
}

type RouteRuleView struct {
	Prefix      string   `json:"prefix"`
	StripPrefix bool     `json:"stripPrefix"`
	Service     string   `json:"service,omitempty"`
	Upstreams   []string `json:"upstreams,omitempty"`
}

func (p *Plane) Status() RouteStatus {
	rules := *p.rules.Load()
	views := make([]RouteRuleView, 0, len(rules))
	for _, rule := range rules {
		views = append(views, RouteRuleView{
			Prefix:      rule.Prefix,
			StripPrefix: rule.StripPrefix,
			Service:     rule.Service,
			Upstreams:   rule.Upstreams,
		})
	}
	st := RouteStatus{
		Routes:     views,
		File:       p.file,
		LoadedAt:   time.Unix(0, p.loadedAt.Load()),
		AutoPrefix: p.AutoPrefix,
	}
	if fi, err := os.Stat(p.file); err == nil {
		st.ModTime = fi.ModTime()
	}
	return st
}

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
