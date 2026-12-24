//go:build !faultinject

package main

import "github.com/suryatejb/geodispatch/internal/raftnode/wal"

// logFS is the log's file system: the real one, in a normal build; see fault_on.go.
func logFS(fs wal.FS) wal.FS { return fs }

// faults describes the fault injection of this build, for geodispatch_server_info.
func faults() string { return "none (built without faultinject)" }
