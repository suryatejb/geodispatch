package wal

import (
	"bytes"
	"crypto/rand"
	"flag"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// syncCounter counts the file syncs of the files it opens (not SyncDir, nor a
// truncation's sync), and makes each take at least delay longer (none in the
// benchmark; a test sets it, to see the sync in the time).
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

// snapshotEvery is the replica's default snapshot interval (Config.SnapshotEvery in
// internal/raftnode): the timed loop snapshots and compacts the log as often, between
// timed calls, so that the log's memory stays as a replica's does.
const snapshotEvery = 10000

// saveSyncTimes opens a new log in dir on fs and times n calls of SaveAll, each of
// perCall entries of size bytes of random data and the hard state, as a replica saves a
// Ready: one frame, written and synced, while the entries fit a frame. Once
// snapshotEvery entries have been saved since the last snapshot, it saves a snapshot and
// compacts the log before the next call, outside the time and the sync counts. It
// returns each call's time, sorted, and the file syncs each call made, in the order of
// the calls (the log's open is not counted). timer is called with true just before each
// stretch of timed calls and with false just after it.
func saveSyncTimes(fs *syncCounter, dir string, n, perCall, size int, timer func(on bool)) ([]time.Duration, []int64, error) {
	l, _, err := Open(fs, dir, Options{Create: true})
	if err != nil {
		return nil, nil, err
	}
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil { // not zeros, which a compressing disk would shrink
		_ = l.Close()
		return nil, nil, err
	}
	ents := make([]Entry, perCall)
	took := make([]time.Duration, 0, n)
	syncs := make([]int64, 0, n)
	var last, snapped uint64
	timer(true)
	for range n {
		if last-snapped >= snapshotEvery {
			timer(false)
			if err := l.SaveSnapshot(Snap{Index: last, Term: 1}, []byte("state")); err != nil {
				_ = l.Close()
				return nil, nil, err
			}
			if err := l.Compact(); err != nil {
				_ = l.Close()
				return nil, nil, err
			}
			snapped = last
			timer(true)
		}
		for j := range ents {
			last++
			ents[j] = Entry{Index: last, Term: 1, Data: data}
		}
		before := fs.syncs.Load()
		start := time.Now()
		if err := l.SaveAll(HardState{Term: 1, Vote: 1, Commit: last}, ents); err != nil {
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
// rounded down, or the last element if that is past the end (q 1), so that the 0.99
// quantile of 100 times is the slowest.
func quantile(sorted []time.Duration, q float64) time.Duration {
	return sorted[min(int(q*float64(len(sorted))), len(sorted)-1)]
}

// saveSyncMetrics gives what the benchmark reports from the sorted times and the syncs
// of each call: the median, the 99th percentile and the slowest, in milliseconds, and
// the syncs per call. It fails if there are no times, if the counts do not match the
// times, or if any call did not sync.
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

// The two sizes measured: a Ready of one small entry, and one of about maxSizePerMsg in
// internal/raftnode (1 MiB), the most entries a follower gets in one message beyond the
// first, as 4,096 entries of 256 bytes (slightly more than a message holds, as etcd Raft
// counts each entry's encoded size): one frame either way. A Ready can be larger.
const (
	smallEntry           = 200
	mibEntries, mibEntry = 4096, 256
)

// BenchmarkSaveSync measures what a replica's log sync costs for a Ready of one small
// entry. Beside Go's mean (ns/op) and bytes per second, it reports the median, the 99th
// percentile and the slowest call, in milliseconds, and the file syncs per call: the
// election timeout's rule (Config.ElectionTicks in internal/raftnode, once it is a
// setting) needs the slowest. The log is in the benchmark's temporary directory, so
// TMPDIR must be on the disk being measured (not a tmpfs). For example:
//
//	TMPDIR=<a directory on that disk> go test -run '^$' -bench 'BenchmarkSaveSync$' \
//	    -benchtime 2000x -count 5 ./internal/raftnode/wal
func BenchmarkSaveSync(b *testing.B) { saveSyncBenchmark(b, 1, smallEntry) }

// BenchmarkSaveSyncMiB is BenchmarkSaveSync for a Ready of about 1 MiB of entries. Each
// call writes about 1.15 MB (each entry's record has 25 bytes of header), so a run of
// 200 calls writes about 230 MB:
//
//	TMPDIR=<a directory on that disk> go test -run '^$' -bench 'BenchmarkSaveSyncMiB$' \
//	    -benchtime 200x -count 5 ./internal/raftnode/wal
func BenchmarkSaveSyncMiB(b *testing.B) { saveSyncBenchmark(b, mibEntries, mibEntry) }

func saveSyncBenchmark(b *testing.B, perCall, size int) {
	b.SetBytes(int64(perCall * size))
	b.StopTimer()
	b.ResetTimer()
	took, syncs, err := saveSyncTimes(&syncCounter{FS: OS{}}, b.TempDir(), b.N, perCall, size, func(on bool) {
		if on {
			b.StartTimer()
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
	took, syncs, err := saveSyncTimes(&syncCounter{FS: OS{}, delay: delay}, t.TempDir(), n, 1, smallEntry, func(bool) {})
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

// The 1 MiB benchmark's calls save every entry they are given, with the hard state, in
// one frame each, and the loop snapshots the log as a replica does: after five calls,
// the reopened log has a snapshot at the third call's last entry (12,288 entries are past
// snapshotEvery), the two calls after it, and their commit. The log refuses entries whose
// indexes do not follow on, so the counts give the indexes. Each entry holds random
// data, not zeros.
func TestSaveSyncTimesSaveEveryEntry(t *testing.T) {
	const n = 5
	dir := t.TempDir()
	_, syncs, err := saveSyncTimes(&syncCounter{FS: OS{}}, dir, n, mibEntries, mibEntry, func(bool) {})
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range syncs {
		if s != 1 {
			t.Errorf("call %d of %d made %d syncs, want 1: a Ready of 1 MiB is one frame", i+1, n, s)
		}
	}
	l, st, err := Open(OS{}, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if st.Snap.Index != 3*mibEntries || len(st.Entries) != 2*mibEntries || st.HardState.Commit != n*mibEntries {
		t.Fatalf("the log has a snapshot at %d, %d entries after it and commit %d; want %d, %d and %d",
			st.Snap.Index, len(st.Entries), st.HardState.Commit, 3*mibEntries, 2*mibEntries, n*mibEntries)
	}
	for i, e := range st.Entries {
		if len(e.Data) != mibEntry {
			t.Fatalf("entry %d of the log has %d bytes, want %d", e.Index, len(e.Data), mibEntry)
		}
		if i == 0 && bytes.Count(e.Data, []byte{0}) == len(e.Data) {
			t.Fatalf("entry %d of the log holds only zeros, not random data", e.Index)
		}
	}
}

// The metrics come from the right elements, in milliseconds, and a call that did not
// sync, no calls, or counts that do not match the times, are an error.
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

// Both benchmarks run, on every test run, for 20 calls each (so that they add little
// load to the other tests), and report each metric: the bytes of entry data per call
// of their size, at least one sync per call, and a slowest time above zero. A benchmark
// that fails shows here only as one that did not run: testing.Benchmark drops its
// output.
func TestBenchmarkSaveSyncRuns(t *testing.T) {
	f := flag.Lookup("test.benchtime")
	old := f.Value.String()
	if err := f.Value.Set("20x"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Value.Set(old) })
	for _, c := range []struct {
		name  string
		bench func(*testing.B)
		bytes int64
	}{{"BenchmarkSaveSync", BenchmarkSaveSync, smallEntry}, {"BenchmarkSaveSyncMiB", BenchmarkSaveSyncMiB, 1 << 20}} {
		r := testing.Benchmark(c.bench)
		if r.N != 20 {
			t.Fatalf("%s ran %d calls, want 20 (0: it failed): %+v", c.name, r.N, r)
		}
		if r.Bytes != c.bytes {
			t.Errorf("%s saved %d bytes of entry data per call, want %d", c.name, r.Bytes, c.bytes)
		}
		for _, unit := range saveSyncUnits {
			if _, ok := r.Extra[unit]; !ok {
				t.Errorf("%s did not report %s: %v", c.name, unit, r.Extra)
			}
		}
		if r.Extra["syncs/op"] < 1 {
			t.Errorf("%s reported %v syncs per call over %d calls", c.name, r.Extra["syncs/op"], r.N)
		}
		if !(r.Extra["max-ms"] > 0) {
			t.Errorf("%s reported a slowest call of %v ms over %d calls", c.name, r.Extra["max-ms"], r.N)
		}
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
