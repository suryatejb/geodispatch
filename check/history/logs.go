package history

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// LineKind is which of the replica's log lines a Line is.
type LineKind int

const (
	// Leader is "replica N is the leader at term T": the replica became leader.
	Leader LineKind = iota + 1
	// Term is "replica N is at term T": the replica reached a new term.
	Term
	// StepDown is "replica N is no longer the leader at term T".
	StepDown
	// Install is "replica N installed a snapshot at index I".
	Install
)

// Line is one replica log line the checks read, with the time the replica logged it.
type Line struct {
	At      time.Time
	Replica uint64
	Kind    LineKind
	N       uint64 // the term, or for Install the snapshot's index
}

// LogTime is the layout of the time at the start of a replica's log lines
// (log.LstdFlags | log.Lmicroseconds), after assignd's prefix "assignd N: ".
const LogTime = "2006/01/02 15:04:05.000000"

var logLine = regexp.MustCompile(`^(?:assignd \d+: )?(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) replica (\d+) (is the leader at term|is at term|is no longer the leader at term|installed a snapshot at index) (\d+)$`)

var kinds = map[string]LineKind{
	"is the leader at term":           Leader,
	"is at term":                      Term,
	"is no longer the leader at term": StepDown,
	"installed a snapshot at index":   Install,
}

// ParseLog reads the lines the checks need from a replica's output; every other line is
// skipped. A line that has a known shape but a time or number that does not parse is an
// error, so that a change in the format can't make the checks see nothing.
func ParseLog(out string, loc *time.Location) ([]Line, error) {
	var lines []Line
	parts := strings.Split(out, "\n")
	// The text after the last newline is a line still being written: it is left for the
	// next read, so that a part of a line is not taken for a line.
	parts = parts[:len(parts)-1]
	for i, s := range parts {
		m := logLine.FindStringSubmatch(strings.TrimSuffix(s, "\r"))
		if m == nil {
			if strings.Contains(s, " replica ") && (strings.Contains(s, " is the leader at term") ||
				strings.Contains(s, " is at term") || strings.Contains(s, " is no longer the leader at term") ||
				strings.Contains(s, " installed a snapshot at index")) {
				return nil, fmt.Errorf("line %d: a replica line in an unknown format: %q", i+1, s)
			}
			continue
		}
		at, err := time.ParseInLocation(LogTime, m[1], loc)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		id, err1 := strconv.ParseUint(m[2], 10, 64)
		n, err2 := strconv.ParseUint(m[4], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("line %d: %q", i+1, s)
		}
		lines = append(lines, Line{At: at, Replica: id, Kind: kinds[m[3]], N: n})
	}
	return lines, nil
}

// FromLogs fills in what the replicas' logs say about the run, from the lines of all of
// them: run.KilledAt and run.Lagging must be set, and lagRestarted is when the lagging
// replica was started again.
//
//   - LeaderAtKill and TermAtKill: the leadership line with the highest term logged
//     before the kill.
//   - HighestTermAtKill: the highest term any replica logged reaching before the kill.
//   - LeaderSteppedDown: the leader logged stopping, at its term or later, before the kill.
//   - LeaderAfter and TermAfter: the leadership line with the highest term logged after
//     the kill; ElectedAt: the first leadership line after the kill at a term above
//     TermAtKill.
//   - LaggingInstalls: the snapshots the lagging replica logged installing after its
//     restart and before the kill.
func (run *Run) FromLogs(lines []Line, lagRestarted time.Time) {
	run.LeaderAtKill, run.TermAtKill, run.HighestTermAtKill = 0, 0, 0
	run.LeaderAfter, run.TermAfter, run.ElectedAt = 0, 0, time.Time{}
	run.LeaderSteppedDown, run.LaggingInstalls = false, 0
	before := func(l Line) bool { return l.At.Before(run.KilledAt) }
	for _, l := range lines {
		switch {
		case l.Kind == Leader && before(l) && l.N > run.TermAtKill:
			run.LeaderAtKill, run.TermAtKill = l.Replica, l.N
		case l.Kind == Leader && !before(l) && l.N > run.TermAfter:
			run.LeaderAfter, run.TermAfter = l.Replica, l.N
		case l.Kind == Term && before(l) && l.N > run.HighestTermAtKill:
			run.HighestTermAtKill = l.N
		}
	}
	for _, l := range lines {
		switch {
		case l.Kind == StepDown && before(l) && l.Replica == run.LeaderAtKill && l.N >= run.TermAtKill:
			run.LeaderSteppedDown = true
		case l.Kind == Install && l.Replica == run.Lagging && before(l) && l.At.After(lagRestarted):
			run.LaggingInstalls++
		case l.Kind == Leader && !before(l) && l.N > run.TermAtKill && (run.ElectedAt.IsZero() || l.At.Before(run.ElectedAt)):
			run.ElectedAt = l.At
		}
	}
}
