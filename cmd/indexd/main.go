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
	"strconv"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/suryatejb/geodispatch/internal/buildinfo"
	"github.com/suryatejb/geodispatch/internal/index"
	"github.com/suryatejb/geodispatch/internal/server"
)

// shutdownGrace is how long calls in progress get to finish after SIGINT or SIGTERM.
const shutdownGrace = 10 * time.Second

// options are the command-line flags.
type options struct {
	listen, metrics string
	resolution      int
	drain           time.Duration
	mutexRate       int
}

func defineFlags(fs *flag.FlagSet) *options {
	o := &options{}
	fs.StringVar(&o.listen, "listen", "127.0.0.1:50051", "gRPC address")
	// Not 9090, which Prometheus itself uses by default.
	fs.StringVar(&o.metrics, "metrics", "127.0.0.1:9095", "HTTP address for /metrics")
	fs.IntVar(&o.resolution, "resolution", 9, "H3 resolution of the index cells (8, 9 or 10)")
	fs.DurationVar(&o.drain, "shutdown-drain", 0,
		"on SIGINT or SIGTERM, report NOT_SERVING for this long before refusing new calls, so that health checks see it first")
	fs.IntVar(&o.mutexRate, "mutex-profile-rate", 0,
		"if above 0, record 1 in this many lock waits and serve them at /debug/pprof/mutex on the metrics address")
	return o
}

func main() {
	o := defineFlags(flag.CommandLine)
	flag.Parse()
	if o.mutexRate > 0 {
		runtime.SetMutexProfileFraction(o.mutexRate)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, stop, *o); err != nil {
		log.Fatal(err)
	}
}

// run serves until ctx ends. stop then restores the default signal handling, so a second
// SIGINT ends the process at once instead of waiting for the shutdown.
func run(ctx context.Context, stop func(), o options) error {
	listen, metricsAddr, resolution := o.listen, o.metrics, o.resolution
	ix, err := index.New(resolution)
	if err != nil {
		return err
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := server.NewMetrics(reg, ix.Len)
	reg.MustRegister(serverInfo(o))

	grpcLis, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	metricsLis, err := net.Listen("tcp", metricsAddr)
	if err != nil {
		_ = grpcLis.Close()
		return err
	}
	// The stats handler times each call from its arrival, so the time it records includes
	// any delay the fault-injection interceptors add.
	g := grpc.NewServer(
		grpc.StatsHandler(metrics.StatsHandler()),
		grpc.ChainUnaryInterceptor(faultInterceptors(ctx, ix)...),
	)
	server.New(ix, metrics, nil).Register(g)
	// The health service keeps its own status and never touches the index, so a server
	// that is busy answering queries still answers health checks.
	healthy := health.NewServer()
	watchesOver, endWatches := context.WithCancel(context.Background())
	defer endWatches()
	healthpb.RegisterHealthServer(g, endingWatches{healthy, watchesOver})

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	if o.mutexRate > 0 {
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
	stop()
	fmt.Println("indexd: shutting down")
	// NOT_SERVING tells health checks to stop sending new calls. They only see it if the
	// server keeps answering for a while, which is what -shutdown-drain is for.
	healthy.Shutdown()
	if o.drain > 0 {
		fmt.Printf("indexd: draining for %v\n", o.drain)
		time.Sleep(o.drain)
	}
	// A health Watch stream never ends on its own, and a graceful stop waits for every
	// call, so open watches would turn every shutdown into a hard stop.
	endWatches()
	done := make(chan struct{})
	go func() { g.GracefulStop(); close(done) }()
	var cutOff error
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		g.Stop()
		cutOff = fmt.Errorf("calls still running after %v were cut off", shutdownGrace)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := web.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if cutOff != nil {
		return cutOff
	}
	fmt.Println("indexd: stopped")
	return nil
}

// serverInfo is always 1. Its labels say how this server was built and started, so that a
// measurement can record the server it ran against, read from the server itself.
func serverInfo(o options) prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "geodispatch_server_info",
		Help: "Always 1. The labels describe how this server was built and started.",
		ConstLabels: prometheus.Labels{
			"resolution":         strconv.Itoa(o.resolution),
			"faults":             faults(),
			"mutex_profile_rate": strconv.Itoa(o.mutexRate),
			"shutdown_drain":     o.drain.String(),
			"gomaxprocs":         strconv.Itoa(runtime.GOMAXPROCS(0)),
			"cpus":               buildinfo.CPUAffinity(),
			"git_commit":         buildinfo.Commit(),
			"go_version":         runtime.Version(),
		},
	})
	g.Set(1)
	return g
}

// endingWatches is the health service, with Watch streams that end once over is done.
type endingWatches struct {
	*health.Server
	over context.Context
}

func (h endingWatches) Watch(req *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	defer context.AfterFunc(h.over, cancel)()
	return h.Server.Watch(req, watchStream{stream, ctx})
}

// watchStream is a Watch stream with its own context.
type watchStream struct {
	healthpb.Health_WatchServer
	ctx context.Context
}

func (s watchStream) Context() context.Context { return s.ctx }
