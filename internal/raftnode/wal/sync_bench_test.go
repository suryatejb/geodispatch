package wal

import (
	"flag"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// syncCounter counts the file syncs of the files it opens (not SyncDir, nor a
// truncation's sync), and makes each take at least
// delay longer (none in the benchmark; a test sets it, to see the sync in the time).
type syncCounter struct {
	FS
	delay time.Duration
	syncs atomic.Int64
}

func (c *syncCounter) Create(name string) (File, error) {
	f, err := c.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return countedFile{f, c}, nil
}

func (c *syncCounter) OpenAppend(name string) (File, error) {
	f, err := c.FS.OpenAppend(name)
	if err != nil {
		return nil, err
	}
	return countedFile{f, c}, nil
}

type countedFile struct {
	File
	c *syncCounter
}

func (f countedFile) Sync() error {
	f.c.syncs.Add(1)
	time.Sleep(f.c.delay)
	return f.File.Sync()
}

// saveSyncTimes opens a new log in dir on fs and times n calls of SaveAll, each of one
// 200-byte entry and the hard state, as a replica saves a Ready with one small entry:
// one frame, written and synced. It returns each call's time, sorted, and the file
// syncs each call made, in the order of the calls (the log's open is not counted). timer is
// called with true just before the first call and with false just after the last.
func saveSyncTimes(fs *syncCounter, dir string, n int, timer func(on bool)) ([]time.Duration, []int64, error) {
	l, _, err := Open(fs, dir, Options{Create: true})
	if err != nil {
		return nil, nil, err
	}
	data := make([]byte, 200)
	took := make([]time.Duration, 0, n)
	syncs := make([]int64, 0, n)
	timer(true)
	for i := range uint64(n) {
		before := fs.syncs.Load()
		start := time.Now()
		if err := l.SaveAll(HardState{Term: 1, Vote: 1, Commit: i + 1}, []Entry{{Index: i + 1, Term: 1, Data: data}}); err != nil {
			_ = l.Close()
			return nil, nil, err
		}
		took = append(took, time.Since(start))
		syncs = append(syncs, fs.syncs.Load()-before)
	}
	timer(false)
	slices.Sort(took)
	return took, syncs, l.Close()
}

// quantile is the value at rank q of the sorted times: the element at index q*len,
// rounded down, so that the 0.99 quantile of 100 times is the slowest.
func quantile(sorted []time.Duration, q float64) time.Duration {
	return sorted[min(int(q*float64(len(sorted))), len(sorted)-1)]
}

// saveSyncMetrics gives what the benchmark reports from the sorted times and the syncs
// of each call: the median, the 99th percentile and the slowest, in milliseconds, and
// the syncs per call. It fails if there are no times, or if any call did not sync.
func saveSyncMetrics(took []time.Duration, syncs []int64) (map[string]float64, error) {
	if len(took) == 0 || len(took) != len(syncs) {
		return nil, fmt.Errorf("%d times and %d sync counts: want one of each per call, at least one", len(took), len(syncs))
	}
	var all int64
	for i, s := range syncs {
		if s < 1 {
			return nil, fmt.Errorf("call %d of %d did not sync: each must", i+1, len(syncs))
		}
		all += s
	}
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	return map[string]float64{
		"p50-ms":   ms(quantile(took, 0.5)),
		"p99-ms":   ms(quantile(took, 0.99)),
		"max-ms":   ms(took[len(took)-1]),
		"syncs/op": float64(all) / float64(len(syncs)),
	}, nil
}

// The metrics the benchmark reports, in this order.
var saveSyncUnits = []string{"p50-ms", "p99-ms", "max-ms", "syncs/op"}

// BenchmarkSaveSync measures what a replica's log sync costs. Beside the mean (ns/op),
// it reports the median, the 99th percentile and the slowest call, in milliseconds, and
// the syncs per call: the election timeout's rule (Config.ElectionTicks in
// internal/raftnode, once it is a setting) needs the slowest. The log is in the
// benchmark's temporary directory, so TMPDIR must be on the disk being measured (not a
// tmpfs). For example:
//
//	TMPDIR=<a directory on that disk> go test -run '^$' -bench BenchmarkSaveSync \
//	    -benchtime 2000x -count 5 ./internal/raftnode/wal
func BenchmarkSaveSync(b *testing.B) {
	took, syncs, err := saveSyncTimes(&syncCounter{FS: OS{}}, b.TempDir(), b.N, func(on bool) {
		if on {
			b.ResetTimer()
		} else {
			b.StopTimer()
		}
	})
	if err != nil {
		b.Fatal(err)
	}
	m, err := saveSyncMetrics(took, syncs)
	if err != nil {
		b.Fatal(err)
	}
	for _, unit := range saveSyncUnits {
		b.ReportMetric(m[unit], unit)
	}
}

// The benchmark's loop times what it says: one sorted time per call, each at least the
// sync's added delay (so the sync is inside the time), and the syncs of each call.
func TestSaveSyncTimesSyncEachSave(t *testing.T) {
	const n, delay = 20, 2 * time.Millisecond
	took, syncs, err := saveSyncTimes(&syncCounter{FS: OS{}, delay: delay}, t.TempDir(), n, func(bool) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(took) != n || len(syncs) != n {
		t.Fatalf("%d times and %d sync counts for %d calls: want one of each per call", len(took), len(syncs), n)
	}
	if !slices.IsSorted(took) {
		t.Fatalf("the times are not sorted: %v", took)
	}
	if took[0] < delay {
		t.Fatalf("the fastest call took %v, under the %v each sync was made to take: the sync is not inside the time", took[0], delay)
	}
	for i, s := range syncs {
		if s < 1 {
			t.Fatalf("call %d of %d made %d syncs: each must sync", i+1, n, s)
		}
	}
}

// The metrics come from the right elements, in milliseconds, and a call that did not
// sync, or no calls, is an error.
func TestSaveSyncMetrics(t *testing.T) {
	took := make([]time.Duration, 200)
	syncs := make([]int64, 200)
	for i := range took {
		took[i] = time.Duration(i+1) * time.Millisecond
		syncs[i] = 1
	}
	syncs[7] = 3 // a call that synced three times
	m, err := saveSyncMetrics(took, syncs)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"p50-ms": 101, "p99-ms": 199, "max-ms": 200, "syncs/op": 1.01}
	for _, unit := range saveSyncUnits {
		if m[unit] != want[unit] {
			t.Errorf("%s: %v, want %v", unit, m[unit], want[unit])
		}
	}
	syncs[41] = 0
	if _, err := saveSyncMetrics(took, syncs); err == nil {
		t.Error("a call without a sync was accepted")
	}
	if _, err := saveSyncMetrics(nil, nil); err == nil {
		t.Error("no calls were accepted")
	}
	syncs[41] = 1 // so that only the lengths differ below
	if _, err := saveSyncMetrics(took, syncs[1:]); err == nil {
		t.Error("200 times with 199 sync counts were accepted")
	}
}

// The benchmark itself runs, on every test run, for 20 calls (so that it adds little
// load to the other tests), and reports each metric: at least one sync per call and a
// slowest time above zero. A benchmark that fails shows here only as one that did not
// run: testing.Benchmark drops its output.
func TestBenchmarkSaveSyncRuns(t *testing.T) {
	f := flag.Lookup("test.benchtime")
	old := f.Value.String()
	if err := f.Value.Set("20x"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Value.Set(old) })
	r := testing.Benchmark(BenchmarkSaveSync)
	if r.N != 20 {
		t.Fatalf("the benchmark ran %d calls, want 20 (0: it failed): %+v", r.N, r)
	}
	for _, unit := range saveSyncUnits {
		if _, ok := r.Extra[unit]; !ok {
			t.Errorf("the benchmark did not report %s: %v", unit, r.Extra)
		}
	}
	if r.Extra["syncs/op"] < 1 || !(r.Extra["max-ms"] > 0) {
		t.Errorf("the benchmark reported %v syncs per call and a slowest call of %v ms over %d calls", r.Extra["syncs/op"], r.Extra["max-ms"], r.N)
	}
}

// quantile takes the element at index q*len, rounded down, and never past the end.
func TestQuantile(t *testing.T) {
	series := func(n int) []time.Duration {
		s := make([]time.Duration, n)
		for i := range s {
			s[i] = time.Duration(i+1) * time.Millisecond
		}
		return s
	}
	for _, c := range []struct {
		n    int
		q    float64
		want time.Duration
	}{
		{200, 0.5, 101 * time.Millisecond}, {200, 0.99, 199 * time.Millisecond}, {200, 1, 200 * time.Millisecond},
		{100, 0.99, 100 * time.Millisecond}, {1, 0.5, time.Millisecond}, {1, 0.99, time.Millisecond},
	} {
		if got := quantile(series(c.n), c.q); got != c.want {
			t.Errorf("quantile %v of 1..%d ms: %v, want %v", c.q, c.n, got, c.want)
		}
	}
}
