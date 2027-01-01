package history

import (
	"strings"
	"testing"
	"time"
)

func logAt(ms int) string { return at(ms).Format(LogTime) }

// canned is a run's log as the replicas write it: replica 1 led at term 2 and was killed
// at 1,000 ms; replica 3 lagged, was restarted at 300 ms and installed a snapshot.
func canned() string {
	return strings.Join([]string{
		"assignd 1: " + logAt(10) + " replica 1 is at term 2",
		"assignd 1: " + logAt(11) + " replica 1 is the leader at term 2",
		"assignd 2: " + logAt(12) + " replica 2 is at term 2",
		"assignd 3: " + logAt(100) + " replica 3 installed a snapshot at index 7", // before its restart
		"assignd 3: " + logAt(400) + " replica 3 installed a snapshot at index 40",
		"assignd 2: " + logAt(500) + " some other line about replica 2",
		"assignd 2: " + logAt(1200) + " replica 2 is at term 3",
		"assignd 2: " + logAt(1250) + " replica 2 is the leader at term 3",
		"assignd 3: " + logAt(1300) + " replica 3 installed a snapshot at index 90", // after the kill
	}, "\n") + "\n"
}

func fromCanned(t *testing.T, extra ...string) Run {
	t.Helper()
	lines, err := ParseLog(canned()+strings.Join(append(extra, ""), "\n"), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	run := Run{Killed: 1, KilledAt: at(1000), Lagging: 3}
	run.FromLogs(lines, at(300))
	return run
}

func TestFromLogs(t *testing.T) {
	run := fromCanned(t)
	if run.LeaderAtKill != 1 || run.TermAtKill != 2 || run.HighestTermAtKill != 2 || run.LeaderSteppedDown {
		t.Errorf("at the kill: %+v", run)
	}
	if run.LeaderAfter != 2 || run.TermAfter != 3 || !run.ElectedAt.Equal(at(1250)) {
		t.Errorf("after the kill: %+v", run)
	}
	if run.LaggingInstalls != 1 { // not the one before its restart, nor the one after the kill
		t.Errorf("installs %d, want 1", run.LaggingInstalls)
	}
}

// Each filter, with a line it must count and lines it must not.
func TestFromLogsFilters(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra string
		check func(Run) bool
	}{
		{"a step-down by the leader before the kill counts", "assignd 1: " + logAt(900) + " replica 1 is no longer the leader at term 2",
			func(r Run) bool { return r.LeaderSteppedDown }},
		{"a step-down at a later term counts", "assignd 1: " + logAt(900) + " replica 1 is no longer the leader at term 4",
			func(r Run) bool { return r.LeaderSteppedDown }},
		{"a step-down after the kill does not", "assignd 1: " + logAt(1000) + " replica 1 is no longer the leader at term 2",
			func(r Run) bool { return !r.LeaderSteppedDown }},
		{"a step-down at an older term does not", "assignd 1: " + logAt(900) + " replica 1 is no longer the leader at term 1",
			func(r Run) bool { return !r.LeaderSteppedDown }},
		{"a step-down by another replica does not", "assignd 2: " + logAt(900) + " replica 2 is no longer the leader at term 2",
			func(r Run) bool { return !r.LeaderSteppedDown }},
		{"a higher term before the kill counts", "assignd 3: " + logAt(999) + " replica 3 is at term 5",
			func(r Run) bool { return r.HighestTermAtKill == 5 }},
		{"a higher term at the kill does not", "assignd 3: " + logAt(1000) + " replica 3 is at term 5",
			func(r Run) bool { return r.HighestTermAtKill == 2 }},
		{"a later leader before the kill is the leader at the kill", "assignd 2: " + logAt(950) + " replica 2 is the leader at term 3",
			func(r Run) bool { return r.LeaderAtKill == 2 && r.TermAtKill == 3 }},
		{"the highest term after the kill wins", "assignd 3: " + logAt(1500) + " replica 3 is the leader at term 4",
			func(r Run) bool { return r.LeaderAfter == 3 && r.TermAfter == 4 && r.ElectedAt.Equal(at(1250)) }},
		{"the first election after the kill is the earliest line", "assignd 3: " + logAt(1100) + " replica 3 is the leader at term 3",
			func(r Run) bool { return r.ElectedAt.Equal(at(1100)) }},
		{"an install by another replica does not count", "assignd 2: " + logAt(500) + " replica 2 installed a snapshot at index 50",
			func(r Run) bool { return r.LaggingInstalls == 1 }},
		{"a second install by the lagging replica counts", "assignd 3: " + logAt(600) + " replica 3 installed a snapshot at index 50",
			func(r Run) bool { return r.LaggingInstalls == 2 }},
	} {
		if r := fromCanned(t, c.extra); !c.check(r) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

// A line in a replica's known shape but with something unexpected is an error, so a
// change of format can't leave the checks with nothing to see.
func TestParseLogRefusesAChangedFormat(t *testing.T) {
	for _, s := range []string{
		"assignd 1: 2026-12-23 00:00:00.000000 replica 1 is the leader at term 2", // another date layout
		"assignd 1: " + logAt(0) + " replica 1 is the leader at term two",
		"assignd 1: " + logAt(0) + " replica x is at term 2",
		"assignd 1: " + logAt(0) + " replica 1 installed a snapshot at index 40 now",
		"assignd 1: " + logAt(0) + " replica 1 is at term 99999999999999999999999",
	} {
		if _, err := ParseLog(s+"\n", time.UTC); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
	lines, err := ParseLog("unrelated\nassignd 1: "+logAt(0)+" replica 1 stops: closed\n", time.UTC)
	if err != nil || len(lines) != 0 {
		t.Errorf("other lines: %v, %v", lines, err)
	}
}

// A replica's output is read while it is written, so its last line may be only a part:
// "term 1" out of "term 12", or a line too short to match. Such a part is left for the
// next read.
func TestParseLogLeavesAPartLine(t *testing.T) {
	full := "assignd 2: " + logAt(5) + " replica 2 is at term 3\n"
	for _, part := range []string{"assignd 2: " + logAt(6) + " replica 2 is at term", "assignd 2: " + logAt(6) + " replica 2 is at term 1"} {
		lines, err := ParseLog(full+part, time.UTC)
		if err != nil || len(lines) != 1 || lines[0].N != 3 {
			t.Errorf("%q: %v, %v", part, lines, err)
		}
	}
}
