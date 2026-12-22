// Package buildinfo describes the running binary and where it runs, for the records that
// measurements are saved with.
package buildinfo

import (
	"os"
	"runtime/debug"
	"strings"
)

// Commit is the commit the binary was built from, as Go records it at build time, with
// " (with uncommitted changes)" if the tree was dirty, or "unknown".
func Commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	return commit(info.Settings)
}

func commit(settings []debug.BuildSetting) string {
	rev, dirty := "unknown", false
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if dirty {
		rev += " (with uncommitted changes)"
	}
	return rev
}

// CPUAffinity is the set of CPUs this process may run on, as taskset left it (Linux
// only), or "unknown".
func CPUAffinity() string {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "unknown"
	}
	return affinity(string(data))
}

func affinity(status string) string {
	for _, line := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return "unknown"
}
