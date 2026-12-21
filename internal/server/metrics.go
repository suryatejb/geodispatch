package server

import (
	"context"
	"math"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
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
			Help: "Time to handle a gRPC call, by method and status code.",
			// 50 microseconds to 2.8 seconds, each bucket 19% wider than the one before.
			// Percentiles read from the buckets decide whether the index lock has to
			// change, by a factor of 3; buckets that double could be off by a factor of 2.
			Buckets: prometheus.ExponentialBuckets(50e-6, math.Pow(2, 0.25), 64),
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
	m.requestsRejected.WithLabelValues("UpdateLocations", "batch_too_large")
	m.requestsRejected.WithLabelValues("FindNearest", "invalid_position")
	m.requestsRejected.WithLabelValues("FindNearest", "k_out_of_range")
	return m
}

// label turns REJECT_REASON_INVALID_SEQ into invalid_seq.
func label(enumName, prefix string) string {
	b := []byte(enumName[len(prefix):])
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

// Interceptor times every call.
func (m *Metrics) Interceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	start := time.Now()
	resp, err := handler(ctx, req)
	m.duration.WithLabelValues(info.FullMethod, status.Code(err).String()).Observe(time.Since(start).Seconds())
	return resp, err
}
