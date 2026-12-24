package raftnode

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// A leader whose log syncs each take 220 ms keeps its leadership with the test clusters'
// election timeout, 50 ticks: a follower waits at least 49 ticks (490 ms at the test
// tick), more than twice the sync. While it syncs, the leader sends nothing. The slowed
// syncs sleep instead of syncing (slowFS with on set), so each takes 220 ms whatever the
// disk does. They are slow only on the leader, and only once it leads, as in a scratch
// experiment of 2026-12-23 in which the production timeout's 10 ticks lost the
// leadership at syncs of 100 ms in 3 of 5 runs and at 150 ms in 5 of 5. With that
// timeout a follower waits at most 19 ticks, under 190 ms here, less than one slowed
// sync, so this test fails (the planted fault short-timeout-slow-syncs). The term and
// the leader of every replica are checked after each update, so a follower that left
// the leader, even only for a pre-vote it lost, is seen if it has not yet come back.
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
	same := func(when string) {
		var all []string
		changed := false
		for _, id := range c.ids {
			s, _ := c.nodes[id].Status()
			all = append(all, fmt.Sprintf("replica %d: term %d, leader %d", id, s.Term, s.Lead))
			changed = changed || s.Term != before.Term || s.Lead != lead
		}
		if changed {
			t.Fatalf("%s, with the leader's syncs taking %v (ElectionTicks %d), the term or the leader changed; before: term %d, leader %d; now: %s",
				when, delay, c.electionTicks, before.Term, lead, strings.Join(all, "; "))
		}
	}
	slow[lead].Store(true)
	start, fromSyncs := time.Now(), syncs.Load()
	for i := range proposals {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("v", i)))
		cancel()
		if err != nil {
			t.Fatalf("update %d of %d, the leader's syncs taking %v each: %v (ElectionTicks %d)", i+1, proposals, delay, err, c.electionTicks)
		}
		same(fmt.Sprintf("after update %d of %d", i+1, proposals))
	}
	took, slowSyncs := time.Since(start), syncs.Load()-fromSyncs
	slow[lead].Store(false)
	if slowSyncs < proposals {
		t.Fatalf("%d slow syncs for %d updates: the leader's syncs were not slowed", slowSyncs, proposals)
	}
	t.Logf("%d updates in %v, with %d slow syncs on the leader, and no election", proposals, took, slowSyncs)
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

// requireProductionTimeout fails a test about elections that does not run at the
// production timeout.
func requireProductionTimeout(t *testing.T, c *cluster) {
	t.Helper()
	if c.electionTicks != DefaultElectionTicks {
		t.Fatalf("a test about elections runs at ElectionTicks %d, not the production %d (productionTimeout)", c.electionTicks, DefaultElectionTicks)
	}
}
