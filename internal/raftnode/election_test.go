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

// A leader whose log syncs each take 200 ms keeps its leadership with the test
// clusters' election timeout, 50 ticks (a follower waits 500 to 990 ms at the test
// tick): while it syncs it sends no heartbeat, but for less than the timeout. The syncs
// are slow only on the leader, and only once it leads, as in a scratch experiment of
// 2026-12-23 that showed the production timeout's 10 ticks losing the leadership at
// syncs of 100 ms or more. With that timeout (a wait of 100 to 190 ms here), each slow
// sync is longer than any follower waits, so this test fails at its first update (the
// planted fault short-timeout-slow-syncs). At 150 ms it failed in only 2 of 3 runs.
func TestSlowSyncsStartNoElection(t *testing.T) {
	const delay, proposals = 200 * time.Millisecond, 15
	slow := map[uint64]*atomic.Bool{1: {}, 2: {}, 3: {}}
	syncs := &atomic.Int64{}
	c := newClusterOn(t, 18, assign.DefaultConfig, never, func(id uint64) wal.FS {
		return slowFS{delay: delay, syncs: syncs, on: slow[id]}
	})
	lead := c.leader()
	c.propose(lead, update("first"))
	c.settle(1)
	before, _ := c.nodes[lead].Status()
	slow[lead].Store(true)
	start, fromSyncs := time.Now(), syncs.Load()
	for i := range proposals {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := c.nodes[lead].Propose(ctx, update(fmt.Sprint("v", i)))
		cancel()
		if err != nil {
			t.Fatalf("update %d of %d, the leader's syncs taking %v each: %v (ElectionTicks %d)", i+1, proposals, delay, err, c.electionTicks)
		}
	}
	took, slowSyncs := time.Since(start), syncs.Load()-fromSyncs
	slow[lead].Store(false)
	if slowSyncs < proposals {
		t.Fatalf("%d slow syncs for %d updates: the leader's syncs were not slowed", slowSyncs, proposals)
	}
	var all []string
	changed := false
	for _, id := range c.ids {
		s, _ := c.nodes[id].Status()
		all = append(all, fmt.Sprintf("replica %d: term %d, leader %d", id, s.Term, s.Lead))
		changed = changed || s.Term != before.Term || s.Lead != lead
	}
	if changed {
		t.Fatalf("the term or the leader changed while the leader's syncs took %v (ElectionTicks %d); before: term %d, leader %d; now: %s",
			delay, c.electionTicks, before.Term, lead, strings.Join(all, "; "))
	}
	t.Logf("%d updates in %v, with %d slow syncs on the leader, and no election", proposals, took, slowSyncs)
}

// productionTimeout gives the tests about elections the timeout replicas run with.
func TestProductionTimeoutIsTheProductionDefault(t *testing.T) {
	c := &cluster{electionTicks: testElectionTicks}
	productionTimeout(c)
	if c.electionTicks != DefaultElectionTicks {
		t.Fatalf("productionTimeout gives ElectionTicks %d, not the production %d", c.electionTicks, DefaultElectionTicks)
	}
}
