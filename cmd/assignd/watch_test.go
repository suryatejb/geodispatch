package main

import (
	"testing"

	"github.com/suryatejb/geodispatch/internal/raftnode"
)

// The status line gives the replica's state, or that its loop did not answer, its
// inbox, and each peer's link both ways, in the order given.
func TestStatusLine(t *testing.T) {
	peers := []raftnode.PeerState{
		{ID: 1, Conn: "READY", Queued: 2, Lost: 0, Sent: 40, Broken: 1},
		{ID: 3, Conn: "TRANSIENT_FAILURE", Queued: 1024, Lost: 7, Sent: 9, Broken: 4},
	}
	from := func(id uint64) int64 { return map[uint64]int64{1: 55, 3: 0}[id] }
	s := raftnode.Status{Lead: 1, Term: 2, Commit: 30, Applied: 29, Waiting: 3}
	if got, want := statusLine(2, s, true, 5, 6, peers, from), "replica 2 status: lead 1, term 2, commit 30, applied 29, waiting 3; inbox 5, dropped 6"+
		"; peer 1: received 55, READY, queued 2, lost 0, sent 40, broken 1"+
		"; peer 3: received 0, TRANSIENT_FAILURE, queued 1024, lost 7, sent 9, broken 4"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got, want := statusLine(2, s, false, 4096, 900, nil, from), "replica 2 status: the Raft loop did not answer within 1s; inbox 4096, dropped 900"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
