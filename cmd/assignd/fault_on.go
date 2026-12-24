//go:build faultinject

// Fault injection, built only with "-tags faultinject": a normal build has none of it.
// It exists to prove that a replica whose log fails exits through the boot-ID marker.

package main

import (
	"errors"
	"flag"
	"fmt"
	"sync/atomic"

	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

var failSyncAfter = flag.Int64("fault-fail-sync-after", -1, "FAULT INJECTION: fail every sync of the log after the first this many (-1 = never; 0 = from the first, at the log's open)")

var errInjected = errors.New("injected sync failure (faultinject)")

// logFS wraps the log's files so that, after -fault-fail-sync-after syncs, every sync
// and every truncation fails: the log can't cut a failed write off, and returns
// wal.ErrUnsafe.
func logFS(fs wal.FS) wal.FS {
	if *failSyncAfter < 0 {
		return fs
	}
	f := &failingFS{FS: fs}
	f.left.Store(*failSyncAfter)
	return f
}

type failingFS struct {
	wal.FS
	left atomic.Int64
}

func (f *failingFS) failing() bool { return f.left.Load() <= 0 }

func (f *failingFS) Create(name string) (wal.File, error) {
	file, err := f.FS.Create(name)
	return failingFile{file, f}, err
}

func (f *failingFS) OpenAppend(name string) (wal.File, error) {
	file, err := f.FS.OpenAppend(name)
	return failingFile{file, f}, err
}

func (f *failingFS) Truncate(name string, size int64) error {
	if f.failing() {
		return errInjected
	}
	return f.FS.Truncate(name, size)
}

type failingFile struct {
	wal.File
	fs *failingFS
}

func (f failingFile) Sync() error {
	if f.fs.left.Add(-1) < 0 {
		return errInjected
	}
	return f.File.Sync()
}

// faults describes the fault injection of this build and run, for geodispatch_server_info.
func faults() string {
	fail := "off"
	if *failSyncAfter >= 0 {
		fail = fmt.Sprintf("after %d syncs", *failSyncAfter)
	}
	return fmt.Sprintf("faultinject build; failing syncs %s", fail)
}
