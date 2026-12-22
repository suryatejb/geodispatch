//go:build !faultinject

package main

import "github.com/suryatejb/geodispatch/internal/raftnode/wal"

// logFS is the log's file system: the real one, in a normal build; see fault_on.go.
func logFS(fs wal.FS) wal.FS { return fs }
