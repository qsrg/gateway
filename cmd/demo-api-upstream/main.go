// demo-api-upstream 是自动服务发现演示微服务：启动 HTTP listener 后直写 etcd 注册。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/qsrg/gateway/pkg/apireg"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:18201", "listen and advertised address")
	service := flag.String("service", "demo-api", "service id used by /api/<service>/...")
	etcd := flag.String("etcd", "127.0.0.1:2379", "etcd endpoint")
	prefix := flag.String("prefix", "/api-services", "etcd registration prefix")
	flag.Parse()

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	registration, err := apireg.Register(apireg.Config{
		Endpoints: []string{*etcd},
		ServiceID: *service,
		Address:   *addr,
		Prefix:    *prefix,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer registration.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"service": *service,
			"address": *addr,
			"path":    r.URL.Path,
		})
	})
	server := &http.Server{Handler: mux}
	go func() {
		log.Printf("demo api upstream %s listening on %s", *service, *addr)
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	registration.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Print(fmt.Errorf("shutdown: %w", err))
	}
}
