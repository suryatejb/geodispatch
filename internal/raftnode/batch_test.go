package raftnode

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// heldFS counts its files' syncs, and holds each sync while hold is set: a test can keep
// a replica inside a log write while proposals wait for it.
type heldFS struct {
	wal.FS
	mu    sync.Mutex
	hold  chan struct{} // nil: a sync does not wait
	syncs atomic.Int64
	held  atomic.Int64 // syncs waiting now
}

func (h *heldFS) setHold(c chan struct{}) { h.mu.Lock(); h.hold = c; h.mu.Unlock() }

func (h *heldFS) Create(name string) (wal.File, error) {
	f, err := h.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return heldFile{f, h}, nil
}

func (h *heldFS) OpenAppend(name string) (wal.File, error) {
	f, err := h.FS.OpenAppend(name)
	if err != nil {
		return nil, err
	}
	return heldFile{f, h}, nil
}

type heldFile struct {
	wal.File
	fs *heldFS
}

func (f heldFile) Sync() error {
	f.fs.mu.Lock()
	hold := f.fs.hold
	f.fs.mu.Unlock()
	if hold != nil {
		f.fs.held.Add(1)
		<-hold
		f.fs.held.Add(-1)
	}
	f.fs.syncs.Add(1)
	return f.File.Sync()
}

// Proposals that wait while the leader writes its log share the next Ready, and so one
// log write and sync, with batching on; with it off (NoBatch), each has its own. The
// replica's log sync is held while the proposals arrive, so that they all wait. The
// group has one replica, so that the held sync can't let another become the leader.
func TestProposalsWaitingTogetherShareASync(t *testing.T) {
	const n = 64
	for _, noBatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("NoBatch=%v", noBatch), func(t *testing.T) {
			dir := t.TempDir()
			fs := &heldFS{FS: wal.OS{}}
			node, err := Start(Config{ID: 1, Peers: []uint64{1}, New: true, LogDir: filepath.Join(dir, "wal"),
				StateDir: filepath.Join(dir, "state"), FS: fs, Rules: assign.DefaultConfig, Transport: NewMemNet(),
				Tick: testTick, ExpireEvery: never, NoBatch: noBatch, Logf: t.Logf})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = node.Stop() })
			waitFor(t, func() bool { s, _ := node.Status(); return s.IsLeader })
			propose := func(vehicle string) error {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				res, err := node.Propose(ctx, update(vehicle))
				if err == nil && res.Code != assign.OK {
					err = fmt.Errorf("%s: %v", vehicle, res.Code)
				}
				return err
			}
			if err := propose("first"); err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			fs.setHold(release)
			errs := make(chan error, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs <- propose(fmt.Sprintf("v%d", i))
				}()
			}
			// The first proposal's Ready waits in its sync; the others wait to be taken.
			waitFor(t, func() bool { return fs.held.Load() > 0 })
			time.Sleep(300 * time.Millisecond)
			before := fs.syncs.Load()
			fs.setHold(nil)
			close(release)
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			syncs := fs.syncs.Load() - before
			t.Logf("%d proposals made durable with %d log syncs", n, syncs)
			switch {
			case noBatch && syncs < n:
				t.Fatalf("with NoBatch, %d proposals took %d syncs: fewer than one each", n, syncs)
			case !noBatch && syncs > n/4:
				t.Fatalf("with batching, %d proposals that waited together took %d syncs, over %d", n, syncs, n/4)
			}
		})
	}
}
