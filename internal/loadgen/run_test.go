package loadgen

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/status"
)

// Waiting for a slot is counted, apart for the warm-up and the measured window, by each
// request's scheduled time. Every request here finds the one slot taken, because each
// takes 20 ms and they are due 1 ms apart.
func TestDispatcherCountsBoundHitsInTheWindow(t *testing.T) {
	start := time.Now()
	slots := make(chan struct{}, 1)
	d := Dispatcher{
		Clock: RealClock{}, Slots: slots, MeasureFrom: start.Add(5 * time.Millisecond),
		Launch: func(f func()) { go f() },
	}
	offsets := make([]time.Duration, 10)
	for i := range offsets {
		offsets[i] = time.Duration(i) * time.Millisecond
	}
	res := d.Run(start, start.Add(time.Minute), offsets, func(Sent) {
		time.Sleep(20 * time.Millisecond)
		<-slots
	})
	if res.Sent != 10 || res.WarmupSlotWaits != 4 || res.SlotWaits != 5 {
		t.Errorf("sent %d, slot waits %d in the warm-up and %d measured; want 10, 4 (requests 1 to 4), 5 (5 to 9)",
			res.Sent, res.WarmupSlotWaits, res.SlotWaits)
	}
	// Request 9 was due at 9 ms and went out after nine 20 ms sends.
	if res.MaxLateness < 150*time.Millisecond {
		t.Errorf("max lateness %v, want at least 150ms", res.MaxLateness)
	}
	if n := sum(res.SentPerSecond); n != res.Sent {
		t.Errorf("per-second sends add up to %d, want %d", n, res.Sent)
	}
}

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

// short runs a stream with the given sender for 500 ms, warm-up included, at 100 requests
// per second, next to a stream whose requests all succeed at once.
func short(t *testing.T, send func(context.Context) error, warmup, timeout, drain time.Duration, inFlight int) (stalled, healthy *Stream, took time.Duration) {
	t.Helper()
	start := time.Now().Add(20 * time.Millisecond)
	const length = 500 * time.Millisecond
	offsets := even(t, Profile{Base: 100, Length: length}, 0)
	stalled = &Stream{Name: "stalled", Offsets: offsets, Send: send, Recorder: NewRecorder(start, length)}
	healthy = &Stream{Name: "healthy", Offsets: offsets, Send: func(context.Context) error { return nil }, Recorder: NewRecorder(start, length)}
	Run(t.Context(), RunConfig{
		Start: start, Length: length, Warmup: warmup,
		RequestTimeout: timeout, Drain: drain, MaxInFlight: inFlight,
	}, []*Stream{stalled, healthy})
	return stalled, healthy, time.Since(start)
}

// Every measured request is in the latency histogram, whatever happened to it.
func accountedFor(t *testing.T, s *Stream) {
	t.Helper()
	_, scheduled, _ := s.Outcome()
	if got := s.Recorder.FromScheduled.TotalCount(); got != int64(scheduled) {
		t.Errorf("%s: %d latencies recorded for %d measured requests", s.Name, got, scheduled)
	}
}

func TestRunMeasuresOnlyAfterTheWarmup(t *testing.T) {
	_, healthy, _ := short(t, func(context.Context) error { return nil }, 100*time.Millisecond, time.Second, 2*time.Second, 8)
	res, scheduled, sent := healthy.Outcome()
	if scheduled != 40 || sent != 40 || res.Sent != 50 || res.Unsent != 0 {
		t.Errorf("measured %d scheduled, %d sent; %d sent in all, %d unsent; want 40, 40, 50, 0", scheduled, sent, res.Sent, res.Unsent)
	}
	accountedFor(t, healthy)
	rec := healthy.Recorder
	if len(rec.Errors) != 0 || rec.Censored != 0 || len(Problems("healthy", CompareRates(scheduled, sent, time.Second), rec)) != 0 {
		t.Errorf("errors %v, censored %d: a clean run has problems", rec.Errors, rec.Censored)
	}
	if n := sum(rec.OKPerSecond); n != 50 {
		t.Errorf("%d OK replies counted per second, want all 50, the warm-up's included", n)
	}
}

// A server that never answers: the first two requests take the two slots and hang, and
// the other 48 are never sent. The run still ends soon after the drain, every request is
// in the histogram (as a lower bound), the hung ones are unfinished in their own stream
// only, and the run is not valid. No warm-up here, so all of them are measured.
func TestRunWithAServerThatNeverAnswers(t *testing.T) {
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	stalled, healthy, took := short(t, hang, 0, time.Minute, 200*time.Millisecond, 2)
	if took > 2*time.Second {
		t.Errorf("the run took %v; the drain should have ended it after about 0.7 s", took)
	}
	res, scheduled, sent := stalled.Outcome()
	rec := stalled.Recorder
	if scheduled != 50 || sent != 2 || rec.Unfinished != 2 || rec.Unsent != 48 || rec.Censored != 50 {
		t.Errorf("%d scheduled, %d sent, %d unfinished, %d unsent, %d censored; want 50, 2, 2, 48, 50",
			scheduled, sent, rec.Unfinished, rec.Unsent, rec.Censored)
	}
	if res.SlotWaits != 1 || res.Unsent != 48 {
		t.Errorf("%d slot waits and %d unsent; want 1 (the third request, which then waited to the end) and 48", res.SlotWaits, res.Unsent)
	}
	accountedFor(t, stalled)
	accountedFor(t, healthy)
	if h := healthy.Recorder; h.Unfinished != 0 || h.Censored != 0 {
		t.Errorf("the healthy stream has %d unfinished and %d censored", h.Unfinished, h.Censored)
	}
	problems := Problems("stalled", CompareRates(scheduled, sent, 400*time.Millisecond), rec)
	if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "no reply") }) ||
		!slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "of its schedule") }) {
		t.Errorf("problems %q, want the unfinished requests and the missed schedule", problems)
	}
	// The first request waited from its time, 0, to the end of the drain.
	if worst := Summarize(rec.FromScheduled).Max; worst < 650 {
		t.Errorf("worst latency %v ms; the first request waited about 700 ms", worst)
	}
}

// A request that fails, here by its own deadline, is counted under its code with the time
// it took, and makes the run invalid; it is not "unfinished".
func TestRunCountsFailedRequests(t *testing.T) {
	slow := func(ctx context.Context) error {
		<-ctx.Done()
		return status.FromContextError(ctx.Err()).Err()
	}
	stalled, _, _ := short(t, slow, 100*time.Millisecond, 30*time.Millisecond, 2*time.Second, 64)
	rec := stalled.Recorder
	_, scheduled, sent := stalled.Outcome()
	if rec.Errors["DeadlineExceeded"] != int64(scheduled) || rec.Unfinished != 0 {
		t.Errorf("errors %v, unfinished %d; want all %d DeadlineExceeded", rec.Errors, rec.Unfinished, scheduled)
	}
	accountedFor(t, stalled)
	if p := Summarize(rec.FromScheduled); p.P50 < 30 {
		t.Errorf("median %v ms; a failure after its 30 ms deadline must count with that time", p.P50)
	}
	problems := Problems("stalled", CompareRates(scheduled, sent, 400*time.Millisecond), rec)
	if len(problems) != 1 || !strings.Contains(problems[0], "failed") {
		t.Errorf("problems %q, want one about the failed requests", problems)
	}
}

func TestRecorderBounds(t *testing.T) {
	base := time.Unix(0, 0)
	r := NewRecorder(base, 3*time.Second)
	r.Record(Sent{Scheduled: base, Sent: base}, base.Add(1500*time.Nanosecond), "") // 1.5 µs
	if got := r.FromScheduled.Max(); got != 2 {
		t.Errorf("1.5 µs recorded as %d µs; values are rounded up, never down", got)
	}
	r.RecordUnsent(base.Add(time.Second), base.Add(3*time.Second))
	r.RecordUnfinished(Sent{Scheduled: base, Sent: base.Add(time.Second)}, base.Add(4*time.Second))
	if r.Unsent != 1 || r.Unfinished != 1 || r.Censored != 2 || r.FromScheduled.TotalCount() != 3 || r.FromSent.TotalCount() != 2 {
		t.Errorf("unsent %d, unfinished %d, censored %d, %d from scheduled, %d from sent",
			r.Unsent, r.Unfinished, r.Censored, r.FromScheduled.TotalCount(), r.FromSent.TotalCount())
	}
	// An OK reply after the last second is counted in the last second.
	r.Record(Sent{Scheduled: base, Sent: base}, base.Add(5*time.Second), "")
	if !slices.Equal(r.OKPerSecond, []int{1, 0, 1}) {
		t.Errorf("OK replies per second %v, want [1 0 1]", r.OKPerSecond)
	}
}

func TestProblems(t *testing.T) {
	clean := NewRecorder(time.Now(), time.Second)
	if p := Problems("x", CompareRates(100, 100, time.Second), clean); len(p) != 0 {
		t.Errorf("a clean stream: %q", p)
	}
	if p := Problems("x", CompareRates(100, 98, time.Second), clean); len(p) != 1 {
		t.Errorf("98%% sent: %q, want one problem", p)
	}
	failed := NewRecorder(time.Now(), time.Second)
	failed.Record(Sent{}, time.Now(), "Unavailable")
	if p := Problems("x", CompareRates(100, 100, time.Second), failed); len(p) != 1 {
		t.Errorf("one failure: %q, want one problem", p)
	}
}
