package raftnode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// powerFS is the real file system with a power switch, which several powerFS may share.
// It records how much of each file a sync made durable, and which files were created
// since their directory was last synced. Once the power is off, every write, sync and
// change fails; restore then does to the files what a power cut would: each loses what
// was written after its last sync, and each file whose directory entry was never
// synced disappears. Armed with a count of writes, the switch turns off just after
// that many more writes, before their sync: the cut always lands where data is
// unsynced.
//
// What it does not model: a rename, a removal and a truncation count as durable at
// once (a real one is durable after the directory's or the file's next sync), and
// directories made by MkdirAll are kept. A torn write (part of one write kept) is the
// log's own tests' concern: here a write is kept whole or lost whole.
type powerFS struct {
	wal.OS
	sw     *powerSwitch
	mu     sync.Mutex
	synced map[string]int64 // the durable size of each file this FS has seen
	fresh  map[string]bool  // created since its directory's last sync
}

type powerSwitch struct {
	off   atomic.Bool
	armed atomic.Int64 // > 0: writes left before the power goes off
}

func newPowerFS(sw *powerSwitch) *powerFS {
	return &powerFS{sw: sw, synced: map[string]int64{}, fresh: map[string]bool{}}
}

var errPowerCut = errors.New("powerFS: the power is off")

type powerFile struct {
	wal.File
	fs   *powerFS
	name string
}

func (f *powerFS) check() error {
	if f.sw.off.Load() {
		return errPowerCut
	}
	return nil
}

func (f *powerFS) Create(name string) (wal.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return nil, err
	}
	file, err := f.OS.Create(name)
	if err != nil {
		return nil, err
	}
	name = filepath.Clean(name)
	f.synced[name], f.fresh[name] = 0, true
	return &powerFile{file, f, name}, nil
}

func (f *powerFS) OpenAppend(name string) (wal.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return nil, err
	}
	file, err := f.OS.OpenAppend(name)
	if err != nil {
		return nil, err
	}
	name = filepath.Clean(name)
	if _, ok := f.synced[name]; !ok { // there before this FS: durable as it is
		info, err := os.Stat(name)
		if err != nil {
			return nil, errors.Join(err, file.Close())
		}
		f.synced[name] = info.Size()
	}
	return &powerFile{file, f, name}, nil
}

func (f *powerFS) Truncate(name string, size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	if err := f.OS.Truncate(name, size); err != nil {
		return err
	}
	if name = filepath.Clean(name); f.synced[name] > size {
		f.synced[name] = size
	}
	return nil
}

func (f *powerFS) Rename(oldName, newName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	if err := f.OS.Rename(oldName, newName); err != nil {
		return err
	}
	oldName, newName = filepath.Clean(oldName), filepath.Clean(newName)
	if size, ok := f.synced[oldName]; ok {
		f.synced[newName] = size
	}
	f.fresh[newName] = f.fresh[oldName]
	delete(f.synced, oldName)
	delete(f.fresh, oldName)
	return nil
}

func (f *powerFS) Remove(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	if err := f.OS.Remove(name); err != nil {
		return err
	}
	delete(f.synced, filepath.Clean(name))
	delete(f.fresh, filepath.Clean(name))
	return nil
}

func (f *powerFS) SyncDir(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	if err := f.OS.SyncDir(dir); err != nil {
		return err
	}
	for name := range f.fresh {
		if filepath.Dir(name) == filepath.Clean(dir) {
			delete(f.fresh, name)
		}
	}
	return nil
}

func (p *powerFile) Write(b []byte) (int, error) {
	p.fs.mu.Lock()
	defer p.fs.mu.Unlock()
	if err := p.fs.check(); err != nil {
		return 0, err
	}
	n, err := p.File.Write(b)
	if p.fs.sw.armed.Load() > 0 && p.fs.sw.armed.Add(-1) == 0 {
		p.fs.sw.off.Store(true)
	}
	return n, err
}

func (p *powerFile) Sync() error {
	p.fs.mu.Lock()
	defer p.fs.mu.Unlock()
	if err := p.fs.check(); err != nil {
		return err
	}
	if err := p.File.Sync(); err != nil {
		return err
	}
	info, err := os.Stat(p.name)
	if err != nil {
		return err
	}
	p.fs.synced[p.name] = info.Size()
	return nil
}

// restore does to the files what the power cut did, and returns the bytes lost and the
// files removed. The caller turns the power on again.
// restore undoes what the power cut lost: files made since their directory was last
// synced are removed, and synced files are cut back to their synced size. It counts the
// bytes lost from the log's segments (records) apart from those lost from other files
// (snapshot files, and the temporary files they are written through).
func (f *powerFS) restore() (logLost, otherLost int64, removed int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := func(name string, n int64) {
		if strings.HasSuffix(name, ".wal") {
			logLost += n
		} else {
			otherLost += n
		}
	}
	for name := range f.fresh {
		// What was written to a file made since its directory was synced is gone with it.
		info, err := os.Stat(name)
		if err != nil {
			return logLost, otherLost, removed, err
		}
		count(name, info.Size())
		if err := os.Remove(name); err != nil {
			return logLost, otherLost, removed, err
		}
		removed++
		delete(f.synced, name)
	}
	f.fresh = map[string]bool{}
	for name, size := range f.synced {
		info, err := os.Stat(name)
		if errors.Is(err, os.ErrNotExist) {
			delete(f.synced, name) // removed outside this FS
			continue
		}
		if err != nil {
			return logLost, otherLost, removed, err
		}
		if info.Size() > size {
			count(name, info.Size()-size)
			if err := os.Truncate(name, size); err != nil {
				return logLost, otherLost, removed, err
			}
		}
	}
	return logLost, otherLost, removed, nil
}

// Every command acknowledged before a power cut that hits all three replicas at once
// is there after they restart from their logs: an acknowledgement means a majority
// had synced the command. The cut lands just after a write, before its sync, while
// commands are in flight. It runs without snapshots, and with a snapshot and a
// compaction every 16 entries, so that the cut can also land in a snapshot's writes.
func TestAcknowledgedCommandsSurviveAPowerCut(t *testing.T) {
	for name, every := range map[string]uint64{"no snapshots": 0, "snapshots": 16} {
		t.Run(name, func(t *testing.T) { powerCut(t, every) })
	}
}

func powerCut(t *testing.T, snapshotEvery uint64) {
	sw := &powerSwitch{}
	power := map[uint64]*powerFS{1: newPowerFS(sw), 2: newPowerFS(sw), 3: newPowerFS(sw)}
	c := newClusterOn(t, 17, assign.DefaultConfig, never, func(id uint64) wal.FS { return power[id] },
		func(c *cluster) { c.snapshotEvery, c.keepEntries = snapshotEvery, 4 })
	lead := c.leader()
	n := c.nodes[lead]
	var (
		mu    sync.Mutex
		acked []string
		wg    sync.WaitGroup
	)
	for w := range 3 { // three callers, so that proposals overlap
		wg.Go(func() {
			for i := 0; ; i++ {
				v := fmt.Sprintf("w%d-%d", w, i)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				res, err := n.Propose(ctx, update(v))
				cancel()
				switch {
				case err == nil && (res.Code != assign.OK || res.Vehicle == nil || res.Vehicle.ID != v):
					t.Errorf("update %s: %+v", v, res)
					return
				case err == nil: // acknowledged, even if the power went off just after
				case sw.off.Load():
					return
				case errors.Is(err, ErrStopped):
					t.Errorf("the replica stopped before the cut: %v", n.Err())
					return
				default: // no leader for a moment, or the outcome is unknown: not acknowledged
					time.Sleep(testTick)
					continue
				}
				mu.Lock()
				acked = append(acked, v)
				mu.Unlock()
			}
		})
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(acked) >= 60 })
	sw.armed.Store(7)
	waitFor(t, sw.off.Load)
	wg.Wait()
	mu.Lock()
	survivors := append([]string(nil), acked...)
	mu.Unlock()
	for _, id := range c.ids {
		c.net.Leave(id)
		_ = c.nodes[id].Stop() // the log's close fails with the power off
		c.nodes[id] = nil
	}
	var logLost, otherLost int64
	var removed int
	for _, id := range c.ids {
		l, o, r, err := power[id].restore()
		if err != nil {
			t.Fatalf("replica %d: restoring: %v", id, err)
		}
		logLost, otherLost, removed = logLost+l, otherLost+o, removed+r
	}
	sw.off.Store(false)
	t.Logf("%d updates acknowledged; the cut lost %d unsynced bytes of log records and %d of snapshot or temporary files, removing %d files made since their directory was synced",
		len(survivors), logLost, otherLost, removed)
	switch {
	case snapshotEvery == 0 && logLost == 0:
		t.Fatal("the cut lost no log records: it did not land where they were unsynced")
	case snapshotEvery > 0 && logLost+otherLost == 0:
		t.Fatal("the cut lost nothing: it did not land in log records or a snapshot's writes while they were unsynced")
	}
	for _, id := range c.ids {
		if err := c.start(id, false); err != nil {
			t.Fatalf("replica %d: restarting after the cut: %v", id, err)
		}
	}
	c.leader()
	c.propose(c.leader(), update("after"))
	c.settle(uint64(len(survivors)) + 1)
	if snapshotEvery > 0 {
		for _, id := range c.ids {
			if s, _ := c.nodes[id].Status(); s.Snapshot == 0 {
				t.Errorf("replica %d has no snapshot after %d commands", id, s.Applied)
			}
		}
	}
	for _, m := range c.stopAndCompare() {
		for _, v := range survivors {
			if _, ok := m.Vehicle(v); !ok {
				t.Fatalf("vehicle %s, acknowledged before the cut, is missing after it", v)
			}
		}
	}
}
