package loadgen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// serverHistogram is indexd's own measure of how long each call took to handle.
const serverHistogram = "geodispatch_rpc_duration_seconds"

// serverInfo describes how indexd was built and started, in its labels.
const serverInfo = "geodispatch_server_info"

// Histograms without labels that a server may serve, read like the call times: assignd's
// commit and snapshot times.
var otherHistograms = []string{"geodispatch_commit_duration_seconds", "geodispatch_snapshot_duration_seconds"}

// Gauges a server may serve, read at both ends of the window: assignd's Raft state and
// the size of its last snapshot.
var watchedGauges = []string{"geodispatch_raft_is_leader", "geodispatch_raft_term", "geodispatch_snapshot_bytes"}

// The update counters, summed over their reasons.
var updateCounters = map[string]string{
	"geodispatch_updates_applied_total":  "applied",
	"geodispatch_updates_rejected_total": "rejected",
	"geodispatch_updates_dropped_total":  "dropped",
}

// BucketQuantile is a percentile read from a histogram with fixed buckets. The true value
// lies between Low and High; Estimate assumes calls are spread evenly between them, as
// Prometheus does.
type BucketQuantile struct {
	Estimate float64  `json:"estimate_ms"`
	Low      float64  `json:"low_ms"`
	High     *float64 `json:"high_ms"` // null if beyond the last bucket
}

// ServerSide is the server's own call times for successful calls in the measured window.
// They include waiting for the index lock, and leave out the network, gRPC's work before
// the handler starts, and the generator's own delay.
type ServerSide struct {
	Count float64        `json:"count"`
	Mean  float64        `json:"mean_ms"` // 0 when Count is 0
	P50   BucketQuantile `json:"p50"`
	P99   BucketQuantile `json:"p99"`
	P999  BucketQuantile `json:"p99_9"`
}

// histogram is one method's call times: upper bounds in seconds, and how many calls were
// at or below each.
type histogram struct {
	bounds []float64 // rising; the last is +Inf
	counts []float64
	sum    float64 // of the values, in seconds
}

// snapshot is one read of the server's metrics.
type snapshot struct {
	times   map[string]histogram // successful calls, by the method's short name
	info    map[string]string    // the labels of geodispatch_server_info
	updates map[string]float64   // applied, rejected and dropped updates
	others  map[string]histogram // otherHistograms that are served, by name
	gauges  map[string]float64   // watchedGauges that are served, by name; NaN kept
}

func parseServer(r io.Reader) (snapshot, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(r)
	if err != nil {
		return snapshot{}, fmt.Errorf("reading metrics: %w", err)
	}
	out := snapshot{times: map[string]histogram{}, updates: map[string]float64{}, others: map[string]histogram{}, gauges: map[string]float64{}}
	for _, m := range families[serverHistogram].GetMetric() {
		labels := labelMap(m)
		if labels["code"] != "OK" {
			continue
		}
		method := labels["method"]
		out.times[method[strings.LastIndex(method, "/")+1:]] = toHistogram(m.GetHistogram())
	}
	if info := families[serverInfo].GetMetric(); len(info) == 1 {
		out.info = labelMap(info[0])
	}
	for family, name := range updateCounters {
		for _, m := range families[family].GetMetric() {
			out.updates[name] += m.GetCounter().GetValue()
		}
	}
	for _, name := range otherHistograms {
		if ms := families[name].GetMetric(); len(ms) == 1 {
			out.others[name] = toHistogram(ms[0].GetHistogram())
		}
	}
	for _, name := range watchedGauges {
		// NaN (a stopped replica's term) is kept here; WatchServer reports it as a gap.
		if ms := families[name].GetMetric(); len(ms) == 1 {
			out.gauges[name] = ms[0].GetGauge().GetValue()
		}
	}
	return out, nil
}

func labelMap(m *dto.Metric) map[string]string {
	out := map[string]string{}
	for _, l := range m.GetLabel() {
		out[l.GetName()] = l.GetValue()
	}
	return out
}

func toHistogram(h *dto.Histogram) histogram {
	var out histogram
	buckets := h.GetBucket()
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].GetUpperBound() < buckets[j].GetUpperBound() })
	for _, b := range buckets {
		if !math.IsInf(b.GetUpperBound(), 1) {
			out.bounds = append(out.bounds, b.GetUpperBound())
			out.counts = append(out.counts, float64(b.GetCumulativeCount()))
		}
	}
	out.bounds = append(out.bounds, math.Inf(1))
	out.counts = append(out.counts, float64(h.GetSampleCount()))
	out.sum = h.GetSampleSum()
	return out
}

// since returns the calls counted after an earlier scrape. A method missing from the
// earlier scrape had no calls yet.
func (h histogram) since(before histogram) (histogram, error) {
	if len(before.bounds) == 0 {
		return h, nil
	}
	if !slices.Equal(before.bounds, h.bounds) {
		return histogram{}, errors.New("the server's histogram buckets changed during the run")
	}
	d := histogram{bounds: h.bounds, counts: make([]float64, len(h.counts)), sum: h.sum - before.sum}
	for i := range h.counts {
		d.counts[i] = h.counts[i] - before.counts[i]
		if d.counts[i] < 0 {
			return histogram{}, errors.New("the server's counters went backwards: it restarted during the run")
		}
	}
	return d, nil
}

// summary is the count, mean and percentiles of h's values.
func (h histogram) summary() ServerSide {
	s := ServerSide{Count: h.counts[len(h.counts)-1], P50: h.quantile(0.5), P99: h.quantile(0.99), P999: h.quantile(0.999)}
	if s.Count > 0 {
		s.Mean = h.sum / s.Count * 1000
	}
	return s
}

func (h histogram) quantile(q float64) BucketQuantile {
	total := h.counts[len(h.counts)-1]
	if total == 0 {
		return BucketQuantile{}
	}
	rank := q * total
	i := sort.Search(len(h.counts)-1, func(i int) bool { return h.counts[i] >= rank })
	low, below := 0.0, 0.0
	if i > 0 {
		low, below = h.bounds[i-1], h.counts[i-1]
	}
	if math.IsInf(h.bounds[i], 1) {
		return BucketQuantile{Estimate: low * 1000, Low: low * 1000}
	}
	high := h.bounds[i] * 1000
	estimate := low*1000 + (high-low*1000)*(rank-below)/(h.counts[i]-below)
	return BucketQuantile{Estimate: estimate, Low: low * 1000, High: &high}
}

func scrape(url string) (snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return snapshot{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return snapshot{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return snapshot{}, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return parseServer(resp.Body)
}

// ServerReport is what the server's own metrics say about the measured window.
type ServerReport struct {
	// Info is how the server was built and started (resolution, build tags, faults,
	// CPUs and more), as it reports itself.
	Info map[string]string `json:"info"`
	// Times are the server's call times, by method.
	Times map[string]ServerSide `json:"call_times"`
	// Updates counts the location updates applied, rejected as invalid, and dropped as
	// not newer than the stored one.
	Updates map[string]float64 `json:"updates"`
	// Histograms are the server's other times in the window, by metric name, for those
	// it serves: assignd's commit and snapshot times.
	Histograms map[string]ServerSide `json:"histograms,omitempty"`
	// Gauges are the server's gauges at the start and the end of the window, by metric
	// name, for those it serves as numbers at both ends: assignd's Raft state and last
	// snapshot size.
	Gauges map[string]GaugeReading `json:"gauges,omitempty"`
	// GaugeGaps are the watched gauges served at one end of the window only, or served
	// as NaN at either: each says what was read at each end.
	GaugeGaps []string `json:"gauge_gaps,omitempty"`
	// RaftChecks says whether the election check (term and leadership the same at both
	// ends) was done: "done", "not served" (the server serves neither gauge, as indexd;
	// assignload counts that as invalid) or "incomplete" (see GaugeGaps), a problem.
	RaftChecks string `json:"raft_checks"`
	// From and To are when the server was read: the end of the warm-up, and after the
	// run's drain and its completes, so later than the client's measured window.
	From time.Time `json:"read_from"`
	To   time.Time `json:"read_to"`
}

// The gauges the election check needs.
var raftGauges = []string{"geodispatch_raft_term", "geodispatch_raft_is_leader"}

// GaugeReading is a gauge read at the start and the end of the measured window.
type GaugeReading struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// Problems lists what makes a run against this server unusable: an update the server
// rejected as invalid means the generator sent bad data.
// A change of Raft term, or of whether the target leads, means an election happened in
// the window: the run measured a failover, not the steady state.
func (r ServerReport) Problems() []string {
	var out []string
	if n := r.Updates["rejected"]; n > 0 {
		out = append(out, fmt.Sprintf("the server rejected %.0f updates as invalid: the generator sent bad data", n))
	}
	if g, ok := r.Gauges["geodispatch_raft_term"]; ok && g.Start != g.End {
		out = append(out, fmt.Sprintf("the server's Raft term went from %.0f to %.0f during the run: there was an election", g.Start, g.End))
	}
	if g, ok := r.Gauges["geodispatch_raft_is_leader"]; ok && g.Start != g.End {
		out = append(out, fmt.Sprintf("whether the server leads changed during the run (from %.0f to %.0f)", g.Start, g.End))
	}
	if r.RaftChecks == "incomplete" {
		out = append(out, fmt.Sprintf("the server's Raft term and leadership could not both be read at both ends of the window (%s): the election check is incomplete", strings.Join(r.GaugeGaps, "; ")))
	}
	return out
}

// WatchServer reads the server's metrics once at the given time, the end of the warm-up.
// The function it returns reads them again and reports what happened in between. Calls
// that straddle the end of the warm-up can land on either side of it.
func WatchServer(url string, from time.Time) func() (ServerReport, error) {
	type result struct {
		s   snapshot
		err error
	}
	first := make(chan result, 1)
	go func() {
		time.Sleep(time.Until(from))
		s, err := scrape(url)
		first <- result{s, err}
	}()
	return func() (ServerReport, error) {
		before := <-first
		if before.err != nil {
			return ServerReport{}, before.err
		}
		to := time.Now()
		after, err := scrape(url)
		if err != nil {
			return ServerReport{}, err
		}
		if after.info == nil {
			return ServerReport{}, fmt.Errorf("%s has no %s: is it an older indexd?", url, serverInfo)
		}
		if !maps.Equal(before.s.info, after.info) {
			return ServerReport{}, errors.New("the server's description changed during the run: it restarted")
		}
		out := ServerReport{Info: after.info, Times: map[string]ServerSide{}, Updates: map[string]float64{}, From: from.UTC(), To: to.UTC()}
		for method, h := range after.times {
			d, err := h.since(before.s.times[method])
			if err != nil {
				return ServerReport{}, err
			}
			out.Times[method] = d.summary()
		}
		for name, h := range after.others {
			d, err := h.since(before.s.others[name])
			if err != nil {
				return ServerReport{}, err
			}
			if out.Histograms == nil {
				out.Histograms = map[string]ServerSide{}
			}
			out.Histograms[name] = d.summary()
		}
		for _, name := range watchedGauges {
			start, atStart := before.s.gauges[name]
			end, atEnd := after.gauges[name]
			switch {
			case !atStart && !atEnd:
			case atStart && atEnd && !math.IsNaN(start) && !math.IsNaN(end):
				if out.Gauges == nil {
					out.Gauges = map[string]GaugeReading{}
				}
				out.Gauges[name] = GaugeReading{Start: start, End: end}
			default:
				out.GaugeGaps = append(out.GaugeGaps, fmt.Sprintf("%s: %s at the start, %s at the end", name, reading(start, atStart), reading(end, atEnd)))
			}
		}
		out.RaftChecks = raftChecks(out.Gauges, before.s.gauges, after.gauges)
		for name, n := range after.updates {
			out.Updates[name] = n - before.s.updates[name]
			if out.Updates[name] < 0 {
				return ServerReport{}, errors.New("the server's counters went backwards: it restarted during the run")
			}
		}
		return out, nil
	}
}

// raftChecks says whether the election check can be done: "done" if both of its gauges
// were read as numbers at both ends, "not served" if neither was served at either end,
// and "incomplete" otherwise.
func raftChecks(read map[string]GaugeReading, start, end map[string]float64) string {
	readBoth, servedAny := true, false
	for _, name := range raftGauges {
		_, ok := read[name]
		_, s := start[name]
		_, e := end[name]
		readBoth = readBoth && ok
		servedAny = servedAny || s || e
	}
	switch {
	case readBoth:
		return "done"
	case !servedAny:
		return "not served"
	}
	return "incomplete"
}

// reading describes a gauge as read at one end of the window.
func reading(v float64, served bool) string {
	switch {
	case !served:
		return "not served"
	case math.IsNaN(v):
		return "NaN"
	}
	return fmt.Sprintf("%g", v)
}

// SaveMutexProfile asks indexd, at the given time, for its mutex profile over the next d,
// rounded up to whole seconds, and writes it to path. The function it returns waits for
// that to finish. metricsURL is indexd's /metrics URL; the profile is served beside it.
func SaveMutexProfile(metricsURL string, from time.Time, d time.Duration, path string) func() error {
	seconds := int((d + time.Second - 1) / time.Second)
	url := strings.TrimSuffix(metricsURL, "/metrics") + fmt.Sprintf("/debug/pprof/mutex?seconds=%d", seconds)
	done := make(chan error, 1)
	go func() {
		time.Sleep(time.Until(from))
		done <- fetchTo(url, time.Duration(seconds)*time.Second+10*time.Second, path)
	}()
	return func() error { return <-done }
}

func fetchTo(url string, timeout time.Duration, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s (is indexd running with -mutex-profile-rate?)", url, resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o600)
}
