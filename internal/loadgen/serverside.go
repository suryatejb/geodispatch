package loadgen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// serverHistogram is indexd's own measure of how long each call took to handle.
const serverHistogram = "geodispatch_rpc_duration_seconds"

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

// histogram is one scrape: upper bounds in seconds, and how many calls were at or below each.
type histogram struct {
	bounds []float64 // rising; the last is +Inf
	counts []float64
}

// parseServer reads the histogram of successful calls for each method, by its short name.
func parseServer(r io.Reader) (map[string]histogram, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(r)
	if err != nil {
		return nil, fmt.Errorf("reading metrics: %w", err)
	}
	out := map[string]histogram{}
	for _, m := range families[serverHistogram].GetMetric() {
		labels := map[string]string{}
		for _, l := range m.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		if labels["code"] != "OK" {
			continue
		}
		method := labels["method"]
		out[method[strings.LastIndex(method, "/")+1:]] = toHistogram(m.GetHistogram())
	}
	return out, nil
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
	if len(before.bounds) != len(h.bounds) {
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

func scrape(url string) (map[string]histogram, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return parseServer(resp.Body)
}

// WatchServer reads the server's histograms once at the given time, the end of the
// warm-up. The function it returns reads them again and gives the call times in between.
// Calls that straddle the end of the warm-up can land on either side of it.
func WatchServer(url string, from time.Time) func() (map[string]ServerSide, error) {
	type result struct {
		h   map[string]histogram
		err error
	}
	first := make(chan result, 1)
	go func() {
		time.Sleep(time.Until(from))
		h, err := scrape(url)
		first <- result{h, err}
	}()
	return func() (map[string]ServerSide, error) {
		before := <-first
		if before.err != nil {
			return nil, before.err
		}
		after, err := scrape(url)
		if err != nil {
			return nil, err
		}
		out := map[string]ServerSide{}
		for method, h := range after {
			d, err := h.since(before.h[method])
			if err != nil {
				return nil, err
			}
			out[method] = ServerSide{Count: d.counts[len(d.counts)-1], P50: d.quantile(0.5), P99: d.quantile(0.99), P999: d.quantile(0.999)}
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
