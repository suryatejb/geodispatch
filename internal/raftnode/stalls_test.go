package raftnode

import (
	"context"
	"fmt"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// A replica records the longest gap between two of its ticks and between two messages
// from each other replica. The leader's log syncs are slowed to 400 ms for one update:
// its loop takes no tick while it syncs, and sends nothing, so its own longest tick gap
// and each follower's longest gap between two of its messages are at least about that.
// (A message is timed as it is handed to the follower, and those sent just before the
// sync may be handed a little late, hence the 300 ms checked.) At the test clusters'
// 50 ticks, a follower waits at least 1.92 s, so the leader keeps its leadership; the
// update's outcome is not what the test checks.
func TestStallsAreRecorded(t *testing.T) {
	const delay, least = 400 * time.Millisecond, 300 * time.Millisecond
	slow := map[uint64]*atomic.Bool{1: {}, 2: {}, 3: {}}
	syncs := &atomic.Int64{}
	c := newClusterOn(t, 19, assign.DefaultConfig, never, func(id uint64) wal.FS {
		return slowFS{delay: delay, syncs: syncs, on: slow[id]}
	})
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	slow[lead].Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_, _ = c.nodes[lead].Propose(ctx, update("slowed"))
	cancel()
	slow[lead].Store(false)
	if syncs.Load() == 0 {
		t.Fatal("no sync was slowed: the test did not stall the leader")
	}
	if got := c.nodes[lead].Stalls().Tick; got < delay {
		t.Errorf("the leader's longest gap between two ticks is %v, under the %v sync its loop waited for", got, delay)
	}
	for _, id := range c.ids {
		if id == lead {
			continue
		}
		if got := c.nodes[id].Stalls().From[lead]; got < least {
			t.Errorf("replica %d's longest gap between two messages from the leader %d is %v, under %v, with the leader silent for a %v sync", id, lead, got, least, delay)
		}
	}
}

// A test cluster reports its stalls as it ends, as a report line with its timing.
func TestTheClusterReportsItsStalls(t *testing.T) {
	var lines []string
	t.Run("cluster", func(t *testing.T) {
		c := newCluster(t, 21, assign.DefaultConfig, never, func(c *cluster) {
			c.reportf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		})
		c.propose(c.leader(), update("first"))
		c.settle(1)
	}) // its cleanup, which reports, has run
	want := regexp.MustCompile(`^report: stalls: the longest gap between two ticks [0-9.]+m?s \(replica [123]\), between two messages [0-9.]+m?s \(from replica [123] to [123]\); the tick is 40ms, ElectionTicks 50$`)
	if len(lines) != 1 || !want.MatchString(lines[0]) {
		t.Fatalf("the cluster reported %q, want one line like %v", lines, want)
	}
}

// A replica that has heard from no other replica reports no message gap, and one tick
// alone no tick gap: a gap needs two of each. The longest gap is kept, not the last; a
// message gap needs two messages of one term from one of the other peers.
func TestStallsNeedTwoOfEach(t *testing.T) {
	n := &Node{cfg: Config{ID: 1, Peers: []uint64{1, 2, 3, 4, 5}}, fromAt: map[uint64]heard{}, longestFrom: map[uint64]time.Duration{}}
	at := time.Unix(100, 0)
	n.noteTick(at)
	n.noteMessage(2, 5, at)
	if s := n.Stalls(); s.Tick != 0 || len(s.From) != 0 {
		t.Fatalf("after one tick and one message: %+v, want no gap", s)
	}
	n.noteTick(at.Add(30 * time.Millisecond))
	n.noteTick(at.Add(40 * time.Millisecond))
	n.noteMessage(2, 5, at.Add(70*time.Millisecond))
	n.noteMessage(3, 5, at.Add(80*time.Millisecond))
	n.noteMessage(2, 5, at.Add(90*time.Millisecond))
	// Replica 4's two messages are 500ms apart, but of two terms; 1 is this replica and
	// 9 is no peer.
	n.noteMessage(4, 5, at)
	n.noteMessage(4, 6, at.Add(500*time.Millisecond))
	n.noteMessage(1, 5, at)
	n.noteMessage(1, 5, at.Add(500*time.Millisecond))
	n.noteMessage(9, 5, at)
	n.noteMessage(9, 5, at.Add(500*time.Millisecond))
	// Replica 5's messages of term 0 (forwarded proposals) neither make a gap nor move
	// its last message: its gap is the 500ms between its two messages of term 5.
	n.noteMessage(5, 5, at)
	n.noteMessage(5, 0, at.Add(10*time.Millisecond))
	n.noteMessage(5, 0, at.Add(20*time.Millisecond))
	n.noteMessage(5, 5, at.Add(500*time.Millisecond))
	s := n.Stalls()
	if s.Tick != 30*time.Millisecond {
		t.Errorf("longest tick gap %v, want the 30ms of the first two ticks", s.Tick)
	}
	if s.From[2] != 70*time.Millisecond || s.From[5] != 500*time.Millisecond || len(s.From) != 2 {
		t.Errorf("message gaps %v, want replica 2's 70ms and replica 5's 500ms only (replica 3 sent one, replica 4's are of two terms, 5's of term 0 not counted, 1 is this replica, 9 no peer)", s.From)
	}
}
