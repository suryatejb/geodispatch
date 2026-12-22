package loadgen

import (
	"fmt"
	"sync"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
)

// Histograms record microseconds, from 1 µs to 60 s, to 3 significant digits.
const (
	histLow    = 1
	histHigh   = 60_000_000
	histDigits = 3
)

func newHistogram() *hdrhistogram.Histogram { return hdrhistogram.New(histLow, histHigh, histDigits) }

// Recorder collects the measurements of one kind of request. It is safe for concurrent use.
//
// Every measured request ends up in FromScheduled, whatever happened to it, so that a
// stalled server can't leave its slowest requests out: a failed request with the time it
// took to fail, and a request that never got a reply, or was never sent, with the time it
// had waited when the run gave up on it. Those last two are lower bounds, counted in
// Censored.
type Recorder struct {
	mu sync.Mutex
	// FromScheduled is latency from the scheduled time to the reply: what a user who
	// asked at that moment would have waited. This is the number that counts.
	FromScheduled *hdrhistogram.Histogram
	// FromSent is latency from the actual send to the reply, for requests that were sent.
	// It leaves out any time the request waited inside the generator, so it can only be
	// lower.
	FromSent *hdrhistogram.Histogram
	// Lag is the generator's own delay: scheduled time to actual send.
	Lag    *hdrhistogram.Histogram
	Errors map[string]int64 // gRPC status code name to count, for replies other than OK
	// Unfinished requests were sent but had no reply when the drain ended. Unsent ones
	// were due but not sent before the stop time.
	Unfinished, Unsent int64
	Censored           int64 // values that are lower bounds: Unfinished + Unsent
	Clamped            int64 // values beyond the histogram range, recorded at its top
	// OKPerSecond counts the OK replies in each second from start, by arrival time, the
	// warm-up's included.
	OKPerSecond []int
	start       time.Time
}

// NewRecorder returns an empty recorder for a run that starts at start and lasts length.
func NewRecorder(start time.Time, length time.Duration) *Recorder {
	return &Recorder{
		FromScheduled: newHistogram(),
		FromSent:      newHistogram(),
		Lag:           newHistogram(),
		Errors:        map[string]int64{},
		OKPerSecond:   make([]int, seconds(length)),
		start:         start,
	}
}

// Record adds one request that got a reply: code is "" for OK, otherwise the name of the
// gRPC status code.
func (r *Recorder) Record(s Sent, done time.Time, code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record(r.Lag, s.Sent.Sub(s.Scheduled))
	r.record(r.FromScheduled, done.Sub(s.Scheduled))
	r.record(r.FromSent, done.Sub(s.Sent))
	if code != "" {
		r.Errors[code]++
		return
	}
	r.countOK(done)
}

// WarmupOK counts an OK reply to a request of the warm-up, which is not measured but
// belongs in OKPerSecond.
func (r *Recorder) WarmupOK(done time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.countOK(done)
}

// countOK adds an OK reply to OKPerSecond; one after the run's last second is counted in
// that second.
func (r *Recorder) countOK(done time.Time) {
	if i := int(done.Sub(r.start) / time.Second); i >= 0 {
		r.OKPerSecond[min(i, len(r.OKPerSecond)-1)]++
	}
}

// RecordUnfinished adds a request that was sent, and had no reply when the run gave up on
// it at the given time.
func (r *Recorder) RecordUnfinished(s Sent, gaveUp time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record(r.Lag, s.Sent.Sub(s.Scheduled))
	r.record(r.FromScheduled, gaveUp.Sub(s.Scheduled))
	r.record(r.FromSent, gaveUp.Sub(s.Sent))
	r.Unfinished++
	r.Censored++
}

// RecordUnsent adds a request that was due at scheduled but not sent before stop.
func (r *Recorder) RecordUnsent(scheduled, stop time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record(r.FromScheduled, stop.Sub(scheduled))
	r.Unsent++
	r.Censored++
}

// record adds d in whole microseconds, rounded up, so that no value reads low.
func (r *Recorder) record(h *hdrhistogram.Histogram, d time.Duration) {
	us := max(histLow, int64((d+time.Microsecond-1)/time.Microsecond))
	if us > histHigh {
		us = histHigh
		r.Clamped++
	}
	_ = h.RecordValue(us) // in range by construction
}

// Percentiles are latencies in milliseconds.
type Percentiles struct {
	Count int64   `json:"count"`
	P50   float64 `json:"p50_ms"`
	P90   float64 `json:"p90_ms"`
	P99   float64 `json:"p99_ms"`
	P999  float64 `json:"p99_9_ms"`
	Max   float64 `json:"max_ms"`
}

// Summarize reads the percentiles from a histogram.
func Summarize(h *hdrhistogram.Histogram) Percentiles {
	ms := func(us int64) float64 { return float64(us) / 1000 }
	return Percentiles{
		Count: h.TotalCount(),
		P50:   ms(h.ValueAtQuantile(50)),
		P90:   ms(h.ValueAtQuantile(90)),
		P99:   ms(h.ValueAtQuantile(99)),
		P999:  ms(h.ValueAtQuantile(99.9)),
		Max:   ms(h.Max()),
	}
}

// MinAchievedShare is the share of the scheduled rate a run must achieve to be valid.
const MinAchievedShare = 0.99

// Rates compares what was scheduled with what was sent, over the measured window.
type Rates struct {
	ScheduledPerSec float64 `json:"scheduled_per_sec"`
	AchievedPerSec  float64 `json:"achieved_per_sec"`
	Share           float64 `json:"achieved_share"`
	Valid           bool    `json:"valid"`
}

// CompareRates says whether enough of the schedule was sent for the run to count.
// Nothing scheduled counts as valid.
func CompareRates(scheduled, sent int, window time.Duration) Rates {
	r := Rates{
		ScheduledPerSec: float64(scheduled) / window.Seconds(),
		AchievedPerSec:  float64(sent) / window.Seconds(),
		Share:           1,
	}
	if scheduled > 0 {
		r.Share = float64(sent) / float64(scheduled)
	}
	r.Valid = r.Share >= MinAchievedShare
	return r
}

// Problems lists what makes a stream's measurements unusable; none means they count. A
// failed request, or one without a reply, means the server or the generator went wrong
// during the run, and the latency of what did succeed would flatter it.
func Problems(name string, rates Rates, rec *Recorder) []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out []string
	if !rates.Valid {
		out = append(out, fmt.Sprintf("%s: sent %.2f%% of its schedule in the measured window, below %.0f%%",
			name, 100*rates.Share, 100*MinAchievedShare))
	}
	var failed int64
	for _, n := range rec.Errors {
		failed += n
	}
	if failed > 0 {
		out = append(out, fmt.Sprintf("%s: %d measured requests failed %v", name, failed, rec.Errors))
	}
	if rec.Unfinished > 0 {
		out = append(out, fmt.Sprintf("%s: %d measured requests had no reply when the drain ended", name, rec.Unfinished))
	}
	return out
}
