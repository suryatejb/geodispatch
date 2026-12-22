package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestCommit(t *testing.T) {
	for _, tt := range []struct {
		settings []debug.BuildSetting
		want     string
	}{
		{nil, "unknown"},
		{[]debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}, {Key: "vcs.modified", Value: "false"}}, "abc"},
		{[]debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}, {Key: "vcs.modified", Value: "true"}}, "abc (with uncommitted changes)"},
	} {
		if got := commit(tt.settings); got != tt.want {
			t.Errorf("%v: %q, want %q", tt.settings, got, tt.want)
		}
	}
}

func TestAffinity(t *testing.T) {
	status := "Name:\tindexd\nCpus_allowed:\t03\nCpus_allowed_list:\t0-1\nMems_allowed:\t1\n"
	if got := affinity(status); got != "0-1" {
		t.Errorf("got %q, want 0-1", got)
	}
	if got := affinity("Name:\tx\n"); got != "unknown" {
		t.Errorf("without the line: %q, want unknown", got)
	}
}
