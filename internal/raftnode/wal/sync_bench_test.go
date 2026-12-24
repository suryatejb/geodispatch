package wal

import (
	"slices"
	"testing"
	"time"
)

// BenchmarkSaveSync measures what a replica's log sync costs: each operation is one
// Save of one 200-byte entry and the hard state, which writes and syncs the segment, as
// a replica does for each Ready that holds entries. Beside the mean (ns/op), it reports
// the median, the 99th percentile and the slowest Save, in milliseconds, which the
// election timeout's rule needs (Config.ElectionTicks in internal/raftnode: a shortest
// wait of at least twice the slowest sync). The log is in the test's temporary
// directory (TMPDIR), which must be on the disk being measured. For example:
//
//	go test -run '^$' -bench BenchmarkSaveSync -benchtime 2000x ./internal/raftnode/wal
func BenchmarkSaveSync(b *testing.B) {
	l, _, err := Open(OS{}, b.TempDir(), Options{Create: true})
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		if err := l.Close(); err != nil {
			b.Error(err)
		}
	}()
	data := make([]byte, 200)
	took := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := range uint64(b.N) {
		start := time.Now()
		if err := l.Save(HardState{Term: 1, Vote: 1, Commit: i + 1}, []Entry{{Index: i + 1, Term: 1, Data: data}}); err != nil {
			b.Fatal(err)
		}
		took = append(took, time.Since(start))
	}
	b.StopTimer()
	slices.Sort(took)
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	b.ReportMetric(ms(took[len(took)/2]), "p50-ms")
	b.ReportMetric(ms(took[len(took)*99/100]), "p99-ms")
	b.ReportMetric(ms(took[len(took)-1]), "max-ms")
}
