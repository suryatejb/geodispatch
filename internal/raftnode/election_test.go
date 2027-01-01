package raftnode

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// A leader whose log syncs each take 900 ms keeps its leadership with the test clusters'
// election timeout, 50 ticks: a follower waits at least about 48 ticks (1.92 s at the
// test tick), more than twice the sync. While it syncs, the leader sends nothing. The slowed
// syncs sleep instead of syncing (slowFS with on set), so each takes 900 ms whatever the
// disk does. They are slow only on the leader, and only once it leads, as in a scratch
// experiment of 2026-12-23 in which the production timeout's 10 ticks (at a 10 ms tick)
// lost the leadership at syncs of 100 ms in 3 of 5 runs and at 150 ms in 5 of 5 (WSL 2,
// 4 of 16 CPUs, the race detector; the notes give the evidence). With that
// timeout a follower waits at most 19 ticks, 760 ms at the test tick, less than one slowed
// sync, so this test fails (the planted fault short-timeout-slow-syncs). (Before #42 the
// test tick was 10 ms and the syncs 220 ms: the same proportions.) The term and
// the leader of every replica are checked after each update, so a follower that left
// the leader, even only for a pre-vote it lost, is seen if it has not yet come back; a
// failure says whether a replica has a new term (an election started) or not. Each
// update makes two slowed syncs on the leader, in two Readys: the entry's Save, then
// the Save of the hard state once the entry commits (the test logs the count per
// update, with -v). The leader sends each Ready's messages after
// its sync, so its silence is one sync; were no message to go out between the two, it
// would be 1.8 s, still under the 1.92 s.
func TestSlowSyncsStartNoElection(t *testing.T) {
	const delay, proposals = 900 * time.Millisecond, 15
	slow := map[uint64]*atomic.Bool{1: {}, 2: {}, 3: {}}
	syncs := &atomic.Int64{}
	c := newClusterOn(t, 18, assign.DefaultConfig, never, func(id uint64) wal.FS {
		return slowFS{delay: delay, syncs: syncs, on: slow[id]}
	})
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	before, _ := c.nodes[lead].Status()
	if !before.IsLeader {
		t.Fatalf("replica %d no longer leads before its syncs are slowed", lead)
	}
	// read gives every replica's term and leader, and whether any has left the leader
	// or its term, or has a new term.
	read := func() (all []string, changed, newTerm bool) {
		for _, id := range c.ids {
			s, ok := c.nodes[id].Status()
			if !ok {
				t.Fatalf("replica %d stopped: %v", id, c.nodes[id].Err())
			}
			all = append(all, fmt.Sprintf("replica %d: term %d, leader %d", id, s.Term, s.Lead))
			changed = changed || s.Term != before.Term || s.Lead != lead
			newTerm = newTerm || s.Term > before.Term
		}
		return all, changed, newTerm
	}
	// fail ends the test, saying whether an election started: it waits up to 2 s for a
	// new term to show, as a follower that has left the leader campaigns.
	fail := func(when, what string) {
		t.Helper()
		all, _, newTerm := read()
		for deadline := time.Now().Add(2 * time.Second); !newTerm && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			all, _, newTerm = read()
		}
		kind := "no replica has a new term (a lost pre-vote, or a step-down)"
		if newTerm {
			kind = "an election started: a replica has a new term"
		}
		t.Fatalf("%s, with the leader's syncs taking %v (ElectionTicks %d): %s; %s; before: term %d, leader %d; now: %s",
			when, delay, c.electionTicks, what, kind, before.Term, lead, strings.Join(all, "; "))
	}
	same := func(when string) {
		t.Helper()
		if _, changed, _ := read(); changed {
			fail(when, "the term or the leader changed")
		}
	}
	slow[lead].Store(true)
	start, fromSyncs := time.Now(), syncs.Load()
	for i := range proposals {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("v", i)))
		cancel()
		if err != nil {
			fail(fmt.Sprintf("update %d of %d", i+1, proposals), err.Error())
		}
		same(fmt.Sprintf("after update %d of %d", i+1, proposals))
	}
	took, slowSyncs := time.Since(start), syncs.Load()-fromSyncs
	slow[lead].Store(false)
	if slowSyncs < proposals {
		t.Fatalf("%d slow syncs for %d updates: the leader's syncs were not slowed", slowSyncs, proposals)
	}
	// Each update waits for at least one slowed sync of the leader's.
	if took < proposals*delay {
		t.Fatalf("%d updates took %v, under %d slowed syncs of %v: the slowed syncs were not in the updates' path", proposals, took, proposals, delay)
	}
	t.Logf("%d updates in %v, with %d slow syncs on the leader (%.2f per update), and no election", proposals, took, slowSyncs, float64(slowSyncs)/proposals)
}

// productionTimeout gives the tests about elections the timeout replicas run with, and
// that timeout is the 10 ticks the notes check against the syncs measured.
func TestProductionTimeoutIsTheProductionDefault(t *testing.T) {
	if DefaultElectionTicks != 10 {
		t.Fatalf("DefaultElectionTicks is %d; the notes justify 10: change them with it", DefaultElectionTicks)
	}
	c := &cluster{electionTicks: testElectionTicks, tick: testTick}
	productionTimeout(c)
	if c.electionTicks != DefaultElectionTicks || c.tick != electionTestTick {
		t.Fatalf("productionTimeout gives ElectionTicks %d at a %v tick, not the production %d at electionTestTick (%v)", c.electionTicks, c.tick, DefaultElectionTicks, electionTestTick)
	}
}

// The test clusters' timing meets the rule against stalls (worstStall): a follower's
// shortest wait, about ElectionTicks-2 ticks, is at least twice the worst stall seen on
// CI, at the test tick and at the tick of the tests about elections.
func TestTheTestTimingWithstandsTheWorstStall(t *testing.T) {
	for _, c := range []struct {
		name  string
		ticks int
		tick  time.Duration
	}{
		{"the test clusters' (testElectionTicks at testTick)", testElectionTicks, testTick},
		{"the tests about elections' (DefaultElectionTicks at electionTestTick)", DefaultElectionTicks, electionTestTick},
	} {
		if wait := time.Duration(c.ticks-2) * c.tick; wait < 2*worstStall {
			t.Errorf("%s shortest wait is %v, under twice the worst stall seen on CI (%v)", c.name, wait, worstStall)
		}
	}
}

// requireProductionTimeout fails a test about elections whose replicas were not started
// with the production timeout at electionTestTick: it reads each replica's own Config.
func requireProductionTimeout(t *testing.T, c *cluster) {
	t.Helper()
	for _, id := range c.ids {
		if got, tick := c.nodes[id].cfg.ElectionTicks, c.nodes[id].cfg.Tick; got != DefaultElectionTicks || tick != electionTestTick {
			t.Fatalf("a test about elections runs replica %d at ElectionTicks %d with a %v tick, not the production %d at electionTestTick, %v (productionTimeout)",
				id, got, tick, DefaultElectionTicks, electionTestTick)
		}
	}
}

// requireTestTiming fails the test unless every replica of c runs at the test clusters'
// timing, testElectionTicks at testTick, as its own Config says.
func requireTestTiming(t *testing.T, c *cluster) {
	t.Helper()
	for _, id := range c.ids {
		if got, tick := c.nodes[id].cfg.ElectionTicks, c.nodes[id].cfg.Tick; got != testElectionTicks || tick != testTick {
			t.Fatalf("a test at the test timing runs replica %d at ElectionTicks %d with a %v tick, not %d at testTick, %v",
				id, got, tick, testElectionTicks, testTick)
		}
	}
}

// A leader keeps its leadership while its only follower stalls again and again. The
// third replica is stopped, so the leader hears from a quorum only through the stalled
// follower. The stalls are the follower's log syncs, slowed (slowFS): its loop takes no
// tick and sends nothing while it syncs, and each update makes it sync. The leader steps
// down only after a whole election timeout of its ticks without a message from the
// follower. The term and the leader of both replicas are checked after each update.
// The cases:
//   - 260 ms, the longest gap between two ticks of the follower whose stall ended a
//     leadership on CI (#42, run 51563746642), at the production timeout, 10 ticks, at
//     electionTestTick: a window of 2.5 s. At the tick these tests had before, 10 ms, it
//     is 100 ms, and the leader steps down (the planted fault old-election-timing).
//   - worstStall at the same timing, and at the test clusters' 50 ticks at testTick, a
//     window of 2 s: the worst stall seen on CI can't end a leadership at either. At
//     the 10 ms tick each fails too (the planted faults old-election-timing-worst and
//     test-tick-at-ten). requireTestTiming checks each replica's own timing. On CI
//     (run 51611432226), the follower's tick gap at the test timing was 1.8 s, the
//     length of two slowed syncs (a follower's own tick gap does not bring its election
//     closer); its longest gap between messages to the leader, which the leader's
//     CheckQuorum sees, was 902 ms. Two stalls with no message between them would still
//     be under the 2 s window; three would not, and could end the leadership
//     (anticipated, not yet encountered). This test does not check that the follower
//     sends between syncs (see the notes on #42's fix,
//     docs/notes/2026-12-24-the-test-clusters-timing-and-the-stalls-on-ci.md).
func TestAStalledFollowerKeepsTheLeader(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stall      time.Duration
		production bool // the production timeout at electionTestTick; else testElectionTicks at testTick
	}{
		{"260ms at the production timeout", 260 * time.Millisecond, true},
		{"the worst stall at the production timeout", worstStall, true},
		{"the worst stall at the test timing", worstStall, false},
	} {
		t.Run(tc.name, func(t *testing.T) { stalledFollowerKeepsTheLeader(t, tc.stall, tc.production) })
	}
}

func stalledFollowerKeepsTheLeader(t *testing.T, stall time.Duration, production bool) {
	const updates = 10
	slow := map[uint64]*atomic.Bool{1: {}, 2: {}, 3: {}}
	syncs := &atomic.Int64{}
	var opts []func(*cluster)
	if production {
		opts = append(opts, productionTimeout)
	}
	c := newClusterOn(t, 20, assign.DefaultConfig, never, func(id uint64) wal.FS {
		return slowFS{delay: stall, syncs: syncs, on: slow[id]}
	}, opts...)
	if production {
		requireProductionTimeout(t, c)
	} else {
		requireTestTiming(t, c)
	}
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	f := follower(c, lead)
	for _, id := range c.ids {
		if id != lead && id != f {
			c.stop(id)
		}
	}
	before, _ := c.nodes[lead].Status()
	state := func() (all string, changed bool) {
		var parts []string
		for _, id := range []uint64{lead, f} {
			s, ok := c.nodes[id].Status()
			if !ok {
				t.Fatalf("replica %d stopped: %v", id, c.nodes[id].Err())
			}
			parts = append(parts, fmt.Sprintf("replica %d: term %d, leader %d", id, s.Term, s.Lead))
			changed = changed || s.Term != before.Term || s.Lead != lead
		}
		return strings.Join(parts, "; "), changed
	}
	slow[f].Store(true)
	start, fromSyncs := time.Now(), syncs.Load()
	for i := range updates {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("v", i)))
		cancel()
		all, changed := state()
		if err != nil || changed {
			t.Fatalf("update %d of %d, with the follower %d stalling %v at each sync (ElectionTicks %d, tick %v): %v; before: term %d, leader %d; now: %s",
				i+1, updates, f, stall, c.electionTicks, c.tick, err, before.Term, lead, all)
		}
	}
	took, stalls := time.Since(start), syncs.Load()-fromSyncs
	slow[f].Store(false)
	if stalls < updates {
		t.Fatalf("%d slowed syncs for %d updates: the follower did not stall", stalls, updates)
	}
	// Each update waits for the follower's slowed sync, the leader's quorum.
	if took < updates*stall {
		t.Fatalf("%d updates took %v, under %d stalls of %v: the stalls were not in the updates' path", updates, took, updates, stall)
	}
	t.Logf("%d updates in %v, with %d stalls of %v on the follower, and the same leader and term", updates, took, stalls, stall)
}

// The most ticks an election timeout may be is the owner's 100 (MaxElectionTicks): the
// time a failover takes grows with it.
func TestMaxElectionTicksIsTheOwnersLimit(t *testing.T) {
	if MaxElectionTicks != 100 {
		t.Fatalf("MaxElectionTicks is %d; the owner set 100", MaxElectionTicks)
	}
}

// The longest timeout Config allows, MaxElectionTicks, is accepted: a group of one
// starts with it and leads, after one timeout, about 98 to 199 ticks. Its tick is 1 ms,
// not the test tick, so that its wait for a leader, about 0.2 s at the most, is far
// under waitFor's 10 s whatever the test tick is; a group of one has no follower to
// lose, so a stall can only delay it.
func TestStartAcceptsTheMostElectionTicks(t *testing.T) {
	dir := t.TempDir()
	n, err := Start(Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"), StateDir: filepath.Join(dir, "state"),
		FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: time.Millisecond, ElectionTicks: MaxElectionTicks, ExpireEvery: never,
		NoBatch: batchOff()})
	if err != nil {
		t.Fatalf("ElectionTicks %d, the most allowed, was refused: %v", MaxElectionTicks, err)
	}
	t.Cleanup(func() { _ = n.Stop() }) // if waitFor fails; a second Stop only waits and returns
	waitFor(t, func() bool { s, _ := n.Status(); return s.IsLeader })
	if err := n.Stop(); err != nil {
		t.Fatal(err)
	}
}

// The shortest timeout Config allows, 2 ticks (one more than the heartbeat's), is
// accepted: a group of one starts with it and leads.
func TestStartAcceptsTwoElectionTicks(t *testing.T) {
	dir := t.TempDir()
	n, err := Start(Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"), StateDir: filepath.Join(dir, "state"),
		FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: testTick, ElectionTicks: 2, ExpireEvery: never,
		NoBatch: batchOff()})
	if err != nil {
		t.Fatalf("ElectionTicks 2, the documented minimum, was refused: %v", err)
	}
	t.Cleanup(func() { _ = n.Stop() }) // if waitFor fails; a second Stop only waits and returns
	waitFor(t, func() bool { s, _ := n.Status(); return s.IsLeader })
	if err := n.Stop(); err != nil {
		t.Fatal(err)
	}
}
