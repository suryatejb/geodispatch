package raftnode

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// gatedFS is the real file system, with every log file's Sync counted, and held, once
// the gate is shut, until it is opened again.
type gatedFS struct {
	wal.OS
	g *syncGate
}

type gatedFile struct {
	wal.File
	g *syncGate
}

type syncGate struct {
	syncs   atomic.Int64
	mu      sync.Mutex
	shut    chan struct{} // nil: open; closed: open again
	entered chan struct{} // told once when a Sync first waits at the shut gate
	once    sync.Once
}

func (f gatedFS) Create(name string) (wal.File, error) {
	x, err := f.OS.Create(name)
	if err != nil {
		return nil, err
	}
	return gatedFile{x, f.g}, nil
}

func (f gatedFS) OpenAppend(name string) (wal.File, error) {
	x, err := f.OS.OpenAppend(name)
	if err != nil {
		return nil, err
	}
	return gatedFile{x, f.g}, nil
}

func (f gatedFile) Sync() error {
	f.g.mu.Lock()
	shut := f.g.shut
	f.g.mu.Unlock()
	if shut != nil {
		f.g.once.Do(func() { close(f.g.entered) })
		<-shut
	}
	f.g.syncs.Add(1)
	return f.File.Sync()
}

func (g *syncGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shut, g.entered, g.once = make(chan struct{}), make(chan struct{}), sync.Once{}
}

func (g *syncGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shut != nil {
		close(g.shut)
		g.shut = nil
	}
}

// The Raft messages a replica has received while its loop was busy are stepped together,
// before the Ready they make is handled, so that they share one log write and sync. A
// follower's log sync is held while the leader commits 41 entries one at a time (with
// the other follower): v0, whose sync is held, and then 40 whose append messages, and
// others, wait in the follower's inbox.
// Once the sync goes on, the follower must catch up in a few syncs, not one per message.
// Handled one message per Ready, as before this change (#94), a loop synced about once
// per message, and at a few hundred commands a second the leader's loop spent nearly all
// its time syncing.
func TestQueuedMessagesShareOneSync(t *testing.T) {
	gates := map[uint64]*syncGate{1: {}, 2: {}, 3: {}}
	c := newClusterOn(t, 1, assign.DefaultConfig, never, func(id uint64) wal.FS { return gatedFS{g: gates[id]} })
	lead := c.leader()
	var f uint64
	for _, id := range c.ids {
		if id != lead {
			f = id
			break
		}
	}
	g := gates[f]
	t.Cleanup(g.open) // before the replicas' Stop (cleanups run last first)
	g.close()
	entered := g.entered
	c.propose(lead, update("v0"))
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("follower %d's log sync was not held within 10 s", f)
	}
	const k = 40
	for i := 1; i <= k; i++ {
		c.propose(lead, update(fmt.Sprint("v", i)))
	}
	waiting, dropped := c.nodes[f].Inbox()
	if waiting < k || dropped > 0 {
		t.Fatalf("follower %d's inbox holds %d messages (%d dropped); the test needs at least %d waiting, none dropped", f, waiting, dropped, k)
	}
	ls, ok := c.nodes[lead].Status()
	if !ok {
		t.Fatalf("leader %d stopped: %v", lead, c.nodes[lead].Err())
	}
	before := g.syncs.Load()
	g.open()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s, ok := c.nodes[f].StatusWithin(time.Second)
		if ok && s.Applied >= ls.Applied {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("follower %d did not apply the leader's %d commands within 10 s (status %+v, answered %v)", f, ls.Applied, s, ok)
		}
		time.Sleep(testTick)
	}
	// The held sync itself, then the one Ready that the waiting messages make (perhaps
	// two, should a tick or a message come between), and a little room: the commit index
	// reaches the follower in the next message or heartbeat.
	if n := g.syncs.Load() - before; n > 5 {
		t.Errorf("follower %d synced its log %d times to catch up on %d waiting messages; want at most 5", f, n, waiting)
	} else {
		t.Logf("report: queued messages: follower %d caught up on %d waiting messages with %d log syncs", f, waiting, n)
	}
}
