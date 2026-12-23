package main

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/suryatejb/geodispatch/internal/raftnode"
)

// With -raft-log, a replica also logs a status line once a second: what tells a replica
// whose loop is stuck from one that is idle, and a link that carries nothing from a
// peer that is down. Raft's own log says what changed; these lines say what didn't.

// received counts the Raft messages a replica received, by sender.
type received struct {
	mu sync.Mutex
	n  map[uint64]int64
}

func newReceived() *received { return &received{n: map[uint64]int64{}} }

func (r *received) add(from uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n[from]++
}

func (r *received) from(id uint64) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[id]
}

// statusLine is one status line: the replica's state, or that its loop did not answer;
// the messages waiting for its loop and those dropped for want of room; and, for each
// peer, the messages received from it, the connection's state, and the messages queued
// for it, dropped from a full queue, and sent, with the streams that broke.
func statusLine(id uint64, s raftnode.Status, answered bool, inbox int, dropped int64, peers []raftnode.PeerState, from func(uint64) int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "replica %d status: ", id)
	if answered {
		fmt.Fprintf(&b, "lead %d, term %d, commit %d, applied %d, waiting %d", s.Lead, s.Term, s.Commit, s.Applied, s.Waiting)
	} else {
		b.WriteString("the Raft loop did not answer within 1s")
	}
	fmt.Fprintf(&b, "; inbox %d, dropped %d", inbox, dropped)
	for _, p := range peers {
		fmt.Fprintf(&b, "; peer %d: received %d, %s, queued %d, lost %d, sent %d, broken %d", p.ID, from(p.ID), p.Conn, p.Queued, p.Lost, p.Sent, p.Broken)
	}
	return b.String()
}

// watch logs line() every period until done is closed.
func watch(done <-chan struct{}, period time.Duration, line func() string, logf func(string, ...any)) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			logf("%s", line())
		}
	}
}

// replicaStatus reads what statusLine needs, waiting at most a second for the loop.
func replicaStatus(id uint64, n *raftnode.Node, tr *raftnode.GRPCTransport, r *received) string {
	s, ok := n.StatusWithin(time.Second)
	inbox, dropped := n.Inbox()
	return statusLine(id, s, ok, inbox, dropped, tr.Peers(), r.from)
}
