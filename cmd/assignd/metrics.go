package main

import (
	"context"
	"math"
	"runtime"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/buildinfo"
	"github.com/suryatejb/geodispatch/internal/raftnode"
	"github.com/suryatejb/geodispatch/internal/server"
)

// metrics are the replica's own measures, served at -metrics: how long each API call
// took to handle, how long each proposal took to be committed and applied, and how long
// each snapshot took to take. Beside them, -metrics serves serverInfo and the Raft
// gauges (registerRaftGauges). Times use indexd's buckets (server.DurationBuckets), so
// that the load generator reads them as it reads indexd's.
type metrics struct {
	calls     *prometheus.HistogramVec
	commits   prometheus.Histogram
	snapshots prometheus.Histogram
	snapBytes prometheus.Gauge
}

func newMetrics(reg prometheus.Registerer) *metrics {
	m := &metrics{
		calls: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "geodispatch_rpc_duration_seconds",
			Help: "Server time per gRPC call, from the request's arrival to the response, " +
				"decoding and encoding included, by method and status code.",
			Buckets: server.DurationBuckets(),
		}, []string{"method", "code"}),
		commits: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "geodispatch_commit_duration_seconds",
			Help: "Time from a proposal made by this replica to its result: the wait to be taken, " +
				"Raft's commit (a quorum's log writes and syncs) and the apply here. Proposals " +
				"that end without a result (a timeout, a cancel, a drop, a lost outcome, a stop, " +
				"or one too big) are not counted; since timeouts are among them, the tail reads low: " +
				"read it with geodispatch_rpc_duration_seconds' calls by code.",
			Buckets: server.DurationBuckets(),
		}),
		snapshots: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "geodispatch_snapshot_duration_seconds",
			Help:    "Time to take a snapshot: encoding the state machine, saving it in the log, compacting the log.",
			Buckets: server.DurationBuckets(),
		}),
		snapBytes: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "geodispatch_snapshot_bytes",
			Help: "Size of the last snapshot this replica took.",
		}),
	}
	reg.MustRegister(m.calls, m.commits, m.snapshots, m.snapBytes)
	return m
}

// serverInfo is always 1. Its labels say how this replica was built and started, so
// that a measurement can record the server it ran against, read from the server itself,
// as indexd's does. Settings given as 0 for "the default" are recorded as given.
func serverInfo(o options) prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "geodispatch_server_info",
		Help: "Always 1. The labels describe how this replica was built and started.",
		ConstLabels: prometheus.Labels{
			"server":         "assignd",
			"id":             strconv.FormatUint(o.id, 10),
			"tick":           o.tick.String(),
			"election_ticks": strconv.Itoa(o.electionTicks),
			"expire_every":   o.expireEvery.String(),
			"snapshot_every": strconv.FormatUint(o.snapshotEvery, 10),
			"keep_entries":   strconv.FormatUint(o.keepEntries, 10),
			"batch":          strconv.FormatBool(o.batch),
			"faults":         faults(),
			"gomaxprocs":     strconv.Itoa(runtime.GOMAXPROCS(0)),
			"cpus":           buildinfo.CPUAffinity(),
			"git_commit":     buildinfo.Commit(),
			"go_version":     runtime.Version(),
		},
	})
	g.Set(1)
	return g
}

// registerRaftGauges serves the replica's Raft term and whether it leads, read from the
// replica at each scrape: a load generator reads them at both ends of its window, and a
// change means an election happened during the run. A stopped replica serves NaN, which
// the load generator reports as a gap, not as a steady state.
func registerRaftGauges(reg prometheus.Registerer, status func() (raftnode.Status, bool)) {
	read := func(f func(raftnode.Status) float64) func() float64 {
		return func() float64 {
			s, ok := status()
			if !ok {
				return math.NaN()
			}
			return f(s)
		}
	}
	reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "geodispatch_raft_term",
			Help: "The replica's Raft term; NaN once it has stopped.",
		}, read(func(s raftnode.Status) float64 { return float64(s.Term) })),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "geodispatch_raft_is_leader",
			Help: "1 if the replica is the group's leader, else 0; NaN once it has stopped.",
		}, read(func(s raftnode.Status) float64 {
			if s.IsLeader {
				return 1
			}
			return 0
		})),
	)
}

func (m *metrics) committed(d time.Duration) { m.commits.Observe(d.Seconds()) }

func (m *metrics) snapshotTaken(d time.Duration, bytes int) {
	m.snapshots.Observe(d.Seconds())
	m.snapBytes.Set(float64(bytes))
}

// knownMethods are recorded by name; any other, a name a client made up, as "other", so
// that a client can't create new time series.
var knownMethods = func() map[string]bool {
	k := map[string]bool{}
	for _, md := range geov1.AssignmentService_ServiceDesc.Methods {
		k["/"+geov1.AssignmentService_ServiceDesc.ServiceName+"/"+md.MethodName] = true
	}
	return k
}()

// statsHandler times every API call, from the moment gRPC starts on it to the moment
// the response is sent, as indexd's does.
type statsHandler struct{ m *metrics }

type methodKey struct{}

func (statsHandler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	method := info.FullMethodName
	if !knownMethods[method] {
		method = "other"
	}
	return context.WithValue(ctx, methodKey{}, method)
}

func (h statsHandler) HandleRPC(ctx context.Context, s stats.RPCStats) {
	end, ok := s.(*stats.End)
	if !ok || end.IsClient() {
		return
	}
	method, _ := ctx.Value(methodKey{}).(string)
	h.m.calls.WithLabelValues(method, status.Code(end.Error).String()).Observe(end.EndTime.Sub(end.BeginTime).Seconds())
}

func (statsHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (statsHandler) HandleConn(context.Context, stats.ConnStats) {}
