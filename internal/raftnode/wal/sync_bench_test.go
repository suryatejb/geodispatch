package wal

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// syncCounter counts the syncs of the files it opens.
type syncCounter struct {
	FS
	syncs atomic.Int64
}

func (c *syncCounter) Create(name string) (File, error) {
	f, err := c.FS.Create(name)
	return countedFile{f, c}, err
}

func (c *syncCounter) OpenAppend(name string) (File, error) {
	f, err := c.FS.OpenAppend(name)
	return countedFile{f, c}, err
}

type countedFile struct {
	File
	c *syncCounter
}

func (f countedFile) Sync() error {
	f.c.syncs.Add(1)
	return f.File.Sync()
}

// saveSyncTimes opens a new log in dir on fs and times n Saves, each of one 200-byte
// entry and the hard state, which writes and syncs the segment, as a replica does for
// each Ready that holds entries. It returns each Save's time, sorted, and the syncs made
// during the Saves (the log's open is not counted).
func saveSyncTimes(fs *syncCounter, dir string, n int, timer func(on bool)) ([]time.Duration, int64, error) {
	l, _, err := Open(fs, dir, Options{Create: true})
	if err != nil {
		return nil, 0, err
	}
	data := make([]byte, 200)
	took := make([]time.Duration, 0, n)
	before := fs.syncs.Load()
	timer(true)
	for i := range uint64(n) {
		start := time.Now()
		if err := l.Save(HardState{Term: 1, Vote: 1, Commit: i + 1}, []Entry{{Index: i + 1, Term: 1, Data: data}}); err != nil {
			_ = l.Close()
			return nil, 0, err
		}
		took = append(took, time.Since(start))
	}
	timer(false)
	syncs := fs.syncs.Load() - before
	slices.Sort(took)
	return took, syncs, l.Close()
}

// quantile is the value at rank q of the sorted times: the element at index q*len,
// rounded down, so that the 0.99 quantile of 100 times is the slowest.
func quantile(sorted []time.Duration, q float64) time.Duration {
	return sorted[min(int(q*float64(len(sorted))), len(sorted)-1)]
}

// BenchmarkSaveSync measures what a replica's log sync costs. Beside the mean (ns/op),
// it reports the median, the 99th percentile and the slowest Save, in milliseconds, and
// the syncs per Save: the election timeout's rule (Config.ElectionTicks in
// internal/raftnode, once it is a setting) needs the slowest. The log is in the
// benchmark's temporary directory (TMPDIR), which must be on the disk being measured.
// For example:
//
//	go test -run '^$' -bench BenchmarkSaveSync -benchtime 2000x ./internal/raftnode/wal
func BenchmarkSaveSync(b *testing.B) {
	fs := &syncCounter{FS: OS{}}
	took, syncs, err := saveSyncTimes(fs, b.TempDir(), b.N, func(on bool) {
		if on {
			b.ResetTimer()
		} else {
			b.StopTimer()
		}
	})
	if err != nil {
		b.Fatal(err)
	}
	if syncs < int64(b.N) {
		b.Fatalf("%d syncs for %d Saves: each Save must sync", syncs, b.N)
	}
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	b.ReportMetric(ms(quantile(took, 0.5)), "p50-ms")
	b.ReportMetric(ms(quantile(took, 0.99)), "p99-ms")
	b.ReportMetric(ms(took[len(took)-1]), "max-ms")
	b.ReportMetric(float64(syncs)/float64(b.N), "syncs/op")
}

// The benchmark's loop times what it says: each Save syncs, one time per Save, sorted.
func TestSaveSyncTimesSyncEachSave(t *testing.T) {
	fs := &syncCounter{FS: OS{}}
	const n = 20
	took, syncs, err := saveSyncTimes(fs, t.TempDir(), n, func(bool) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(took) != n || !slices.IsSorted(took) || took[0] <= 0 {
		t.Fatalf("%d times for %d Saves, sorted %v, the fastest %v: want one positive time per Save, sorted", len(took), n, slices.IsSorted(took), took[0])
	}
	if syncs < n {
		t.Fatalf("%d syncs for %d Saves: each Save must sync", syncs, n)
	}
}

// quantile takes the element at index q*len, rounded down, and never past the end.
func TestQuantile(t *testing.T) {
	times := make([]time.Duration, 200)
	for i := range times {
		times[i] = time.Duration(i+1) * time.Millisecond
	}
	for _, c := range []struct {
		q    float64
		want time.Duration
	}{{0.5, 101 * time.Millisecond}, {0.99, 199 * time.Millisecond}, {1, 200 * time.Millisecond}} {
		if got := quantile(times, c.q); got != c.want {
			t.Errorf("quantile %v of 1..200 ms: %v, want %v", c.q, got, c.want)
		}
	}
}
