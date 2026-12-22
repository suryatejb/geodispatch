package server

import (
	"context"
	"math"
	"slices"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// Metrics are the server's Prometheus metrics. Every reason is registered at zero, so a
// dashboard shows a flat line, not a gap, until the first one happens.
type Metrics struct {
	applied          prometheus.Counter
	rejected         *prometheus.CounterVec
	dropped          *prometheus.CounterVec
	requestsRejected *prometheus.CounterVec
	duration         *prometheus.HistogramVec
}

// NewMetrics registers the metrics. vehicles reports how many vehicles the index holds.
func NewMetrics(reg prometheus.Registerer, vehicles func() int) *Metrics {
	m := &Metrics{
		applied: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "geodispatch_updates_applied_total",
			Help: "Location updates stored in the index.",
		}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "geodispatch_updates_rejected_total",
			Help: "Invalid location updates, by reason.",
		}, []string{"reason"}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "geodispatch_updates_dropped_total",
			Help: "Valid location updates that were not newer than the stored one, by reason.",
		}, []string{"reason"}),
		requestsRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "geodispatch_requests_rejected_total",
			Help: "Whole requests refused, by method and reason.",
		}, []string{"method", "reason"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "geodispatch_rpc_duration_seconds",
			Help: "Server time per gRPC call, from the request's arrival to the response, " +
				"decoding and encoding included, by method and status code.",
			Buckets: DurationBuckets(),
		}, []string{"method", "code"}),
	}
	vehicleCount := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "geodispatch_vehicles_indexed",
		Help: "Vehicles the index knows, available or not.",
	}, func() float64 { return float64(vehicles()) })
	reg.MustRegister(m.applied, m.rejected, m.dropped, m.requestsRejected, m.duration, vehicleCount)

	for name, value := range pb.RejectReason_value {
		if value != 0 && pb.RejectReason(value) != pb.RejectReason_REJECT_REASON_STALE_SEQ { //nolint:staticcheck // SA1019: skipping the deprecated value on purpose
			m.rejected.WithLabelValues(label(name, "REJECT_REASON_"))
		}
	}
	for name, value := range pb.DropReason_value {
		if value != 0 {
			m.dropped.WithLabelValues(label(name, "DROP_REASON_"))
		}
	}
	m.requestsRejected.WithLabelValues(pb.LocationService_UpdateLocations_FullMethodName, "batch_too_large")
	m.requestsRejected.WithLabelValues(pb.QueryService_FindNearest_FullMethodName, "invalid_position")
	m.requestsRejected.WithLabelValues(pb.QueryService_FindNearest_FullMethodName, "k_out_of_range")
	return m
}

// DurationBuckets are the upper bounds of the call-time histogram: 50 microseconds to
// about 2.8 seconds, each 19% above the one before, so that a percentile read from them is
// off by at most 19%. The targets of 20 ms (p99) and 50 ms (p99.9) are bounds themselves,
// so whether a target is met can be read exactly.
func DurationBuckets() []float64 {
	b := append(prometheus.ExponentialBuckets(50e-6, math.Pow(2, 0.25), 64), 0.020, 0.050)
	slices.Sort(b)
	return b
}

// label turns REJECT_REASON_INVALID_SEQ into invalid_seq. A name without the prefix,
// which only a value missing from the enum has, becomes "unknown".
func label(enumName, prefix string) string {
	rest, ok := strings.CutPrefix(enumName, prefix)
	if !ok || rest == "" {
		return "unknown"
	}
	b := []byte(rest)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func (m *Metrics) updateApplied() { m.applied.Inc() }

func (m *Metrics) updateRejected(r pb.RejectReason) {
	m.rejected.WithLabelValues(label(r.String(), "REJECT_REASON_")).Inc()
}

func (m *Metrics) updateDropped(r pb.DropReason) {
	m.dropped.WithLabelValues(label(r.String(), "DROP_REASON_")).Inc()
}

func (m *Metrics) requestRejected(method, reason string) {
	m.requestsRejected.WithLabelValues(method, reason).Inc()
}

// StatsHandler times every call, from the moment gRPC starts on it to the moment the
// response is sent. Unlike an interceptor, it also sees calls that fail before the handler
// runs: a request that can't be decoded, or one that is too large. Those are recorded with
// the status code gRPC gives them.
func (m *Metrics) StatsHandler() stats.Handler { return statsHandler{m} }

type statsHandler struct{ m *Metrics }

type methodKey struct{}

// knownMethods are recorded by name. The name comes from the client, so any other is
// recorded as "other": a client sending made-up names can't create new time series. (gRPC
// answers unknown methods without calling the stats handler today, so this is a guard.)
var knownMethods = map[string]bool{
	pb.LocationService_UpdateLocations_FullMethodName: true,
	pb.QueryService_FindNearest_FullMethodName:        true,
	healthpb.Health_Check_FullMethodName:              true,
	healthpb.Health_Watch_FullMethodName:              true,
}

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
	h.m.duration.WithLabelValues(method, status.Code(end.Error).String()).Observe(end.EndTime.Sub(end.BeginTime).Seconds())
}

func (statsHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (statsHandler) HandleConn(context.Context, stats.ConnStats) {}
