// Command indexd serves the spatial index over gRPC: location updates in, nearest-vehicle
// queries out, with Prometheus metrics on a separate HTTP address.
//
// Both addresses default to 127.0.0.1, so nothing is reachable from other machines unless
// asked for. Port 0 picks a free port; the chosen addresses are printed on startup.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/suryatejb/geodispatch/internal/index"
	"github.com/suryatejb/geodispatch/internal/server"
)

// shutdownGrace is how long calls in progress get to finish after SIGINT or SIGTERM.
const shutdownGrace = 10 * time.Second

func main() {
	listen := flag.String("listen", "127.0.0.1:50051", "gRPC address")
	metricsAddr := flag.String("metrics", "127.0.0.1:9090", "HTTP address for /metrics")
	resolution := flag.Int("resolution", 9, "H3 resolution of the index cells (8, 9 or 10)")
	mutexRate := flag.Int("mutex-profile-rate", 0,
		"if above 0, record 1 in this many lock waits and serve them at /debug/pprof/mutex on the metrics address")
	flag.Parse()
	if *mutexRate > 0 {
		runtime.SetMutexProfileFraction(*mutexRate)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *listen, *metricsAddr, *resolution, *mutexRate > 0); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, listen, metricsAddr string, resolution int, mutexProfile bool) error {
	ix, err := index.New(resolution)
	if err != nil {
		return err
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := server.NewMetrics(reg, ix.Len)

	grpcLis, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	metricsLis, err := net.Listen("tcp", metricsAddr)
	if err != nil {
		return err
	}
	// The metrics interceptor is outermost, so the time it measures includes everything.
	interceptors := append([]grpc.UnaryServerInterceptor{metrics.Interceptor}, faultInterceptors(ctx, ix)...)
	g := grpc.NewServer(grpc.ChainUnaryInterceptor(interceptors...))
	server.New(ix, metrics, nil).Register(g)
	// The health service keeps its own status and never touches the index, so a server
	// that is busy answering queries still answers health checks.
	healthy := health.NewServer()
	healthpb.RegisterHealthServer(g, healthy)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	if mutexProfile {
		// Only the mutex profile: no other profiling endpoint is served. With ?seconds=N
		// it covers the next N seconds only.
		mux.Handle("/debug/pprof/mutex", pprof.Handler("mutex"))
	}
	web := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	errs := make(chan error, 2)
	go func() { errs <- g.Serve(grpcLis) }()
	go func() { errs <- web.Serve(metricsLis) }()
	fmt.Printf("indexd: grpc=%s metrics=%s resolution=%d\n", grpcLis.Addr(), metricsLis.Addr(), resolution)

	select {
	case <-ctx.Done():
	case err := <-errs:
		return err
	}
	fmt.Println("indexd: shutting down")
	healthy.Shutdown() // report NOT_SERVING, so load balancers stop sending new calls
	done := make(chan struct{})
	go func() { g.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		g.Stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := web.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	fmt.Println("indexd: stopped")
	return nil
}
