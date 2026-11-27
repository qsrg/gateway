// testlb 仅用于 e2e：模拟前置 L7 的 MCP 会话哈希与普通轮询，不用于生产。
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
)

type testLB struct {
	targets []*url.URL
	healthy []*atomic.Bool
	counter atomic.Uint64
}

func main() {
	listen := flag.String("listen", "127.0.0.1:18090", "listen address")
	upstreams := flag.String("upstreams", "http://127.0.0.1:18080,http://127.0.0.1:18081", "comma separated gateway origins")
	flag.Parse()
	lb := &testLB{}
	for _, raw := range strings.Split(*upstreams, ",") {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			log.Fatal(err)
		}
		lb.targets = append(lb.targets, u)
		healthy := new(atomic.Bool)
		healthy.Store(true)
		lb.healthy = append(lb.healthy, healthy)
	}
	log.Printf("test lb listening on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, lb))
}

func (lb *testLB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sticky := strings.HasPrefix(r.URL.Path, "/mcp") || strings.HasPrefix(r.URL.Path, "/_admin/mcp-sessions/") || strings.HasPrefix(r.URL.Path, "/_console/api/sessions/")
	var start int
	if sticky {
		key := r.Header.Get("Mcp-Session-Id")
		if key == "" {
			// initialize：先生成 key，再按它选 owner，并把同一个 key 作为会话种子传给网关。
			key = fmt.Sprintf("%032x", lb.counter.Add(1))
			r.Header.Set("X-Gateway-Session-Seed", key)
		}
		score := sha256.Sum256([]byte(key))
		start = int(score[0]) % len(lb.targets)
	} else {
		start = int(lb.counter.Add(1)) % len(lb.targets)
	}
	for n := 0; n < len(lb.targets); n++ {
		idx := (start + n) % len(lb.targets)
		if !lb.healthy[idx].Load() {
			continue
		}
		target := lb.targets[idx]
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				pr.SetXForwarded()
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				lb.healthy[idx].Store(false)
				log.Printf("mark target %s unhealthy: %v", target, err)
				http.Error(w, "gateway unavailable", http.StatusBadGateway)
			},
		}
		rp.ServeHTTP(w, r)
		return
	}
	http.Error(w, "no healthy gateway", http.StatusServiceUnavailable)
}
