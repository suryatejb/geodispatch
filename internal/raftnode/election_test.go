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

// A leader whose log syncs each take 220 ms keeps its leadership with the test clusters'
// election timeout, 50 ticks: a follower waits at least about 48 ticks (480 ms at the
// test tick), more than twice the sync. While it syncs, the leader sends nothing. The slowed
// syncs sleep instead of syncing (slowFS with on set), so each takes 220 ms whatever the
// disk does. They are slow only on the leader, and only once it leads, as in a scratch
// experiment of 2026-12-23 in which the production timeout's 10 ticks lost the
// leadership at syncs of 100 ms in 3 of 5 runs and at 150 ms in 5 of 5 (WSL 2, 4 of 16 CPUs,
// the race detector; the notes give the evidence). With that
// timeout a follower waits at most 19 ticks, under 190 ms here, less than one slowed
// sync, so this test fails (the planted fault short-timeout-slow-syncs). The term and
// the leader of every replica are checked after each update, so a follower that left
// the leader, even only for a pre-vote it lost, is seen if it has not yet come back; a
// failure says whether a replica has a new term (an election started) or not. Each
// update makes two slowed syncs on the leader, in two Readys: the entry's Save, then
// the Save of the hard state once the entry commits (the test logs the count per
// update, with -v). The leader sends each Ready's messages after
// its sync, so its silence is one sync; were no message to go out between the two, it
// would be 440 ms, still under the 480 ms.
func TestSlowSyncsStartNoElection(t *testing.T) {
	const delay, proposals = 220 * time.Millisecond, 15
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
	c := &cluster{electionTicks: testElectionTicks}
	productionTimeout(c)
	if c.electionTicks != DefaultElectionTicks {
		t.Fatalf("productionTimeout gives ElectionTicks %d, not the production %d", c.electionTicks, DefaultElectionTicks)
	}
}

// requireProductionTimeout fails a test about elections whose replicas were not started
// with the production timeout: it reads each replica's own Config.
func requireProductionTimeout(t *testing.T, c *cluster) {
	t.Helper()
	for _, id := range c.ids {
		if got := c.nodes[id].cfg.ElectionTicks; got != DefaultElectionTicks {
			t.Fatalf("a test about elections runs replica %d at ElectionTicks %d, not the production %d (productionTimeout)", id, got, DefaultElectionTicks)
		}
	}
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
		FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: time.Millisecond, ElectionTicks: MaxElectionTicks, ExpireEvery: never})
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
		FS: wal.OS{}, Rules: assign.DefaultConfig, Transport: NewMemNet(), Tick: testTick, ElectionTicks: 2, ExpireEvery: never})
	if err != nil {
		t.Fatalf("ElectionTicks 2, the documented minimum, was refused: %v", err)
	}
	t.Cleanup(func() { _ = n.Stop() }) // if waitFor fails; a second Stop only waits and returns
	waitFor(t, func() bool { s, _ := n.Status(); return s.IsLeader })
	if err := n.Stop(); err != nil {
		t.Fatal(err)
	}
}
