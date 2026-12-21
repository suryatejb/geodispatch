package loadgen

import (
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
type Recorder struct {
	mu sync.Mutex
	// FromScheduled is latency from the scheduled time to the reply: what a user who
	// asked at that moment would have waited. This is the number that counts.
	FromScheduled *hdrhistogram.Histogram
	// FromSent is latency from the actual send to the reply. It leaves out any time the
	// request waited inside the generator, so it can only be lower.
	FromSent *hdrhistogram.Histogram
	// Lag is the generator's own delay: scheduled time to actual send.
	Lag     *hdrhistogram.Histogram
	Errors  map[string]int64 // gRPC status code name to count
	Clamped int64            // values beyond the histogram range, recorded at its top
}

// NewRecorder returns an empty recorder.
func NewRecorder() *Recorder {
	return &Recorder{
		FromScheduled: newHistogram(),
		FromSent:      newHistogram(),
		Lag:           newHistogram(),
		Errors:        map[string]int64{},
	}
}

// Record adds one finished request. A failed request is counted under its error and
// left out of the latency histograms.
func (r *Recorder) Record(s Sent, done time.Time, errCode string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record(r.Lag, s.Sent.Sub(s.Scheduled))
	if errCode != "" {
		r.Errors[errCode]++
		return
	}
	r.record(r.FromScheduled, done.Sub(s.Scheduled))
	r.record(r.FromSent, done.Sub(s.Sent))
}

func (r *Recorder) record(h *hdrhistogram.Histogram, d time.Duration) {
	us := max(histLow, d.Microseconds())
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
