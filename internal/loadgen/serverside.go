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
	P50   BucketQuantile `json:"p50"`
	P99   BucketQuantile `json:"p99"`
	P999  BucketQuantile `json:"p99_9"`
}

// histogram is one method's call times: upper bounds in seconds, and how many calls were
// at or below each.
type histogram struct {
	bounds []float64 // rising; the last is +Inf
	counts []float64
}

// snapshot is one read of the server's metrics.
type snapshot struct {
	times   map[string]histogram // successful calls, by the method's short name
	info    map[string]string    // the labels of geodispatch_server_info
	updates map[string]float64   // applied, rejected and dropped updates
}

func parseServer(r io.Reader) (snapshot, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(r)
	if err != nil {
		return snapshot{}, fmt.Errorf("reading metrics: %w", err)
	}
	out := snapshot{times: map[string]histogram{}, updates: map[string]float64{}}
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
	d := histogram{bounds: h.bounds, counts: make([]float64, len(h.counts))}
	for i := range h.counts {
		d.counts[i] = h.counts[i] - before.counts[i]
		if d.counts[i] < 0 {
			return histogram{}, errors.New("the server's counters went backwards: it restarted during the run")
		}
	}
	return d, nil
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
}

// Problems lists what makes a run against this server unusable: an update the server
// rejected as invalid means the generator sent bad data.
func (r ServerReport) Problems() []string {
	if n := r.Updates["rejected"]; n > 0 {
		return []string{fmt.Sprintf("the server rejected %.0f updates as invalid: the generator sent bad data", n)}
	}
	return nil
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
		out := ServerReport{Info: after.info, Times: map[string]ServerSide{}, Updates: map[string]float64{}}
		for method, h := range after.times {
			d, err := h.since(before.s.times[method])
			if err != nil {
				return ServerReport{}, err
			}
			out.Times[method] = ServerSide{Count: d.counts[len(d.counts)-1], P50: d.quantile(0.5), P99: d.quantile(0.99), P999: d.quantile(0.999)}
		}
		for name, n := range after.updates {
			out.Updates[name] = n - before.s.updates[name]
			if out.Updates[name] < 0 {
				return ServerReport{}, errors.New("the server's counters went backwards: it restarted during the run")
			}
		}
		return out, nil
	}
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
