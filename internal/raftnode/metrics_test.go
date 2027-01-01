package raftnode

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// slowFS is the real file system with slowed file syncs, which it counts, in one of two
// modes. With on nil, every sync sleeps for delay and then syncs. With on set, a sync is
// slowed only while on is true, and then it sleeps for delay instead of syncing, so that
// it takes delay whatever the disk does; while on is false, a sync is the real one, and
// is not counted.
type slowFS struct {
	wal.OS
	delay time.Duration
	syncs *atomic.Int64
	on    *atomic.Bool
}

type slowFile struct {
	wal.File
	fs slowFS
}

func (f slowFile) Sync() error {
	switch {
	case f.fs.on == nil:
		time.Sleep(f.fs.delay)
		f.fs.syncs.Add(1)
	case f.fs.on.Load():
		time.Sleep(f.fs.delay)
		f.fs.syncs.Add(1)
		return nil
	}
	return f.File.Sync()
}

func (f slowFS) Create(name string) (wal.File, error) {
	file, err := f.OS.Create(name)
	if err != nil {
		return nil, err
	}
	return slowFile{file, f}, nil
}

func (f slowFS) OpenAppend(name string) (wal.File, error) {
	file, err := f.OS.OpenAppend(name)
	if err != nil {
		return nil, err
	}
	return slowFile{file, f}, nil
}

// lines keeps a replica's log lines.
type lines struct {
	t  *testing.T
	mu sync.Mutex
	ls []string
}

func (l *lines) logf(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	l.mu.Lock()
	l.ls = append(l.ls, s)
	l.mu.Unlock()
	l.t.Log(s)
}

func (l *lines) matching(re *regexp.Regexp) [][]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out [][]string
	for _, s := range l.ls {
		if m := re.FindStringSubmatch(s); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// startOne starts a group of one replica with cfg's changes.
func startOne(t *testing.T, fs wal.FS, edit func(*Config)) (*Node, *lines) {
	t.Helper()
	dir := t.TempDir()
	l := &lines{t: t}
	cfg := Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"), StateDir: filepath.Join(dir, "state"),
		FS: fs, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: testTick, ElectionTicks: testElectionTicks,
		ExpireEvery: never, Logf: l.logf, NoBatch: batchOff()}
	edit(&cfg)
	checkMode(t)
	n, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop() })
	waitFor(t, func() bool { s, _ := n.Status(); return s.IsLeader })
	return n, l
}

// OnCommitted is told of every proposal answered with a result, once, with the time
// from Propose's call to the result, and of none that ends with an error. Each log sync
// here takes at least 20 ms, and a proposal is answered only once its entry is synced,
// so every time reported must be at least that: a time taken from a later point (after
// the commit, say) would be shorter.
func TestOnCommittedTimesEachAnsweredProposal(t *testing.T) {
	const n, delay = 20, 20 * time.Millisecond
	var mu sync.Mutex
	var times []time.Duration
	fs := slowFS{delay: delay, syncs: &atomic.Int64{}}
	node, _ := startOne(t, fs, func(c *Config) {
		c.OnCommitted = func(d time.Duration) { mu.Lock(); times = append(times, d); mu.Unlock() }
	})
	before := fs.syncs.Load()
	for i := range n {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		res, err := node.Propose(ctx, update(fmt.Sprintf("v%d", i)))
		cancel()
		if err != nil || res.Code != assign.OK {
			t.Fatalf("proposal %d: %v, %v", i, res.Code, err)
		}
	}
	t.Logf("%d log syncs for the %d proposals", fs.syncs.Load()-before, n)
	if err := node.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := node.Propose(context.Background(), update("after the stop")); !errors.Is(err, ErrStopped) {
		t.Fatalf("a proposal to the stopped replica: %v, want ErrStopped", err)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("%d proposals answered; times reported: %v", n, times)
	if len(times) != n {
		t.Fatalf("%d times reported for %d proposals answered with a result (and one ended with an error)", len(times), n)
	}
	for i, d := range times {
		if d < delay {
			t.Fatalf("proposal %d reported as %v: under the %v its log sync takes", i, d, delay)
		}
	}
}

var tookRe = regexp.MustCompile(`^replica 1 took a snapshot at index ([0-9]+): ([0-9]+) bytes in (.+)$`)

// Each snapshot the replica takes is reported to OnSnapshot, with its size and how long
// it took, and written in the log; the last one is the one the replica reports in its
// Status.
func TestOnSnapshotReportsEachSnapshotTaken(t *testing.T) {
	type taken struct {
		took  time.Duration
		bytes int
	}
	var mu sync.Mutex
	var got []taken
	node, l := startOne(t, wal.OS{}, func(c *Config) {
		c.SnapshotEvery, c.KeepEntries = 20, 5
		c.OnSnapshot = func(d time.Duration, b int) { mu.Lock(); got = append(got, taken{d, b}); mu.Unlock() }
	})
	for i := range 70 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		res, err := node.Propose(ctx, update(fmt.Sprintf("v%d", i)))
		cancel()
		if err != nil || res.Code != assign.OK {
			t.Fatalf("proposal %d: %v, %v", i, res.Code, err)
		}
	}
	s, _ := node.Status()
	if err := node.Stop(); err != nil {
		t.Fatal(err)
	}
	logged := l.matching(tookRe)
	mu.Lock()
	defer mu.Unlock()
	if len(got) < 3 || len(got) != len(logged) {
		t.Fatalf("%d snapshots reported and %d logged, after 70 entries with one every 20: want the same number, at least 3", len(got), len(logged))
	}
	for i, m := range logged {
		b, _ := strconv.Atoi(m[2])
		took, err := time.ParseDuration(m[3])
		if err != nil || b != got[i].bytes || took != got[i].took || b == 0 || took <= 0 {
			t.Fatalf("snapshot %d: logged %q, reported %v and %d bytes", i, m[0], got[i].took, got[i].bytes)
		}
	}
	if last, _ := strconv.ParseUint(logged[len(logged)-1][1], 10, 64); last != s.Snapshot {
		t.Fatalf("the last snapshot logged is at index %d, the replica's status says %d", last, s.Snapshot)
	}
}
