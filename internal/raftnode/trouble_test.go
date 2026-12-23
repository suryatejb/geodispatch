package raftnode

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// lines keeps the lines the replicas log, for a test to read.
type lines struct {
	mu  sync.Mutex
	all []string
}

func (l *lines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, fmt.Sprintf(format, args...))
}

// matching returns the lines re matches.
func (l *lines) matching(re *regexp.Regexp) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.all {
		if re.MatchString(s) {
			out = append(out, s)
		}
	}
	return out
}

// slowSyncFS is the real file system whose file syncs take 5 ticks more while slow is
// set.
type slowSyncFS struct {
	wal.OS
	slow *atomic.Bool
}

type slowSyncFile struct {
	wal.File
	slow *atomic.Bool
}

func (f slowSyncFS) Create(name string) (wal.File, error) {
	file, err := f.OS.Create(name)
	return slowSyncFile{file, f.slow}, err
}

func (f slowSyncFS) OpenAppend(name string) (wal.File, error) {
	file, err := f.OS.OpenAppend(name)
	return slowSyncFile{file, f.slow}, err
}

func (f slowSyncFile) Sync() error {
	if f.slow.Load() {
		time.Sleep(5 * testTick)
	}
	return f.File.Sync()
}

var (
	slowSyncLine = regexp.MustCompile(`^replica ([0-9]+): a log write and sync took [0-9.]+m?s \(the tick is 10ms\)`)
	lateTickLine = regexp.MustCompile(`^replica ([0-9]+): [0-9.]+m?s between two ticks \(the tick is 10ms\)`)
	dropLine     = regexp.MustCompile(`^replica ([0-9]+) dropped a proposal: raft proposal dropped \(as State[A-Za-z]+, leader 0, term [0-9]+\)`)
	moreLine     = regexp.MustCompile(`; [0-9]+ more since the last such line, the longest [0-9.]+m?s$`)
)

// perReplica counts the lines by the replica each names.
func perReplica(ls []string, re *regexp.Regexp) map[string]int {
	n := map[string]int{}
	for _, s := range ls {
		n[re.FindStringSubmatch(s)[1]]++
	}
	return n
}

// While every log sync takes 5 ticks more, for 2.5 s of updates, each replica logs its
// slow log writes and the ticks that came late, each at most once a second, and a later
// line says how many it left out.
func TestSlowSyncsAndLateTicksAreLogged(t *testing.T) {
	var slow atomic.Bool
	got := &lines{}
	c := newClusterOn(t, 25, assign.DefaultConfig, never, func(uint64) wal.FS { return slowSyncFS{wal.OS{}, &slow} },
		func(c *cluster) { c.logf = got.logf })
	c.leader()
	slow.Store(true)
	start := time.Now()
	for i := 0; time.Since(start) < 2500*time.Millisecond; i++ {
		c.proposeRetrying(update(fmt.Sprint("v", i)))
	}
	slow.Store(false)
	took := time.Since(start)
	for _, k := range []struct {
		name string
		re   *regexp.Regexp
	}{{"slow log writes", slowSyncLine}, {"late ticks", lateTickLine}} {
		ls := got.matching(k.re)
		if len(ls) == 0 {
			t.Fatalf("no line about %s in %v of 50 ms syncs", k.name, took.Round(time.Millisecond))
		}
		// At most one a second for each replica: the first, then one per second after it.
		most := int(took/time.Second) + 2
		for id, n := range perReplica(ls, k.re) {
			if n > most {
				t.Errorf("replica %s logged %d lines about %s in %v: more than one a second", id, n, k.name, took.Round(time.Millisecond))
			}
		}
		more := 0
		for _, s := range ls {
			if moreLine.MatchString(s) {
				more++
			}
		}
		if more == 0 {
			t.Errorf("no line about %s says how many it left out: %q", k.name, ls)
		}
	}
}

// A proposal Raft drops, here on a replica left with no leader, is logged with the
// replica's state, and twenty dropped at once give one line.
func TestADroppedProposalIsLogged(t *testing.T) {
	got := &lines{}
	c := newClusterOn(t, 26, assign.DefaultConfig, never, func(uint64) wal.FS { return wal.OS{} },
		func(c *cluster) { c.logf = got.logf })
	lead := c.leader()
	for _, id := range c.ids {
		if id != lead {
			c.stop(id)
		}
	}
	// CheckQuorum: the leader steps down once it has heard from no follower for an
	// election timeout.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(testTick) {
		if s, _ := c.nodes[lead].Status(); s.Lead == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the leader, alone, did not step down within 10 s")
		}
	}
	for i := range 20 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("v", i)))
		cancel()
		if !errors.Is(err, ErrDropped) {
			t.Fatalf("proposal %d on a replica with no leader: %v, want ErrDropped", i, err)
		}
	}
	ls := got.matching(dropLine)
	if len(ls) == 0 {
		t.Fatalf("no line about the dropped proposals; the replicas logged %q", got.matching(regexp.MustCompile("")))
	}
	if len(ls) > 2 {
		t.Errorf("%d lines about 20 proposals dropped at once: %q", len(ls), ls)
	}
}
