// Package history records what the clients of an assignment shard did and saw during a
// failure test, and checks the run: the leader was really killed, a lagging replica
// caught up from a snapshot, no acknowledged assignment was lost, and how long writes
// were unavailable.
//
// The checks are pure functions of a Run, so that their known-bad inputs (a run where
// the leader is never killed, one where the replica catches up from the log) can be
// fed to them, from real runs and from runs built in a test.
package history

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// Outcome is what a client learned from one call.
type Outcome int

const (
	// OK means the shard answered with a result, which says what the command did.
	OK Outcome = iota + 1
	// Unknown means the call failed in a way that leaves open whether the command was
	// applied (the replica went away, the deadline passed, the leader changed).
	Unknown
	// Failed means the call was refused before it could be applied.
	Failed
)

// Op is one call: an Assign, a Complete or an UpdateVehicle.
type Op struct {
	Client     int
	Kind       string // "assign", "complete" or "update"
	Vehicle    string
	Key        string // the idempotency key, for assign and complete
	Start, End time.Time
	Outcome    Outcome
	// For OK: the result's code ("OK", "CONFLICT", ...), and the assignment it made or
	// ended, with its fencing token.
	Code         string
	AssignmentID string
	Token        uint64
	Retried      bool // the result is that of an earlier call with the same key
	// Current and CurrentState are, for a retried assign, the assignment as it is now:
	// its ID and state ("ACTIVE", "COMPLETED", "EXPIRED").
	Current, CurrentState string
}

// Acknowledged reports whether the op is an assignment the shard acknowledged as made.
func (o Op) Acknowledged() bool {
	return o.Kind == "assign" && o.Outcome == OK && o.Code == "OK" && o.AssignmentID != ""
}

// Recorder collects ops from many clients.
type Recorder struct {
	mu  sync.Mutex
	ops []Op
}

// Add records one op.
func (r *Recorder) Add(op Op) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, op)
}

// Ops returns a copy of the ops recorded, in the order they ended.
func (r *Recorder) Ops() []Op {
	r.mu.Lock()
	defer r.mu.Unlock()
	ops := slices.Clone(r.ops)
	slices.SortStableFunc(ops, func(a, b Op) int { return a.End.Compare(b.End) })
	return ops
}

// Run is everything a failure test's checks look at.
type Run struct {
	Ops []Op
	// The replica killed, when, and what the replicas' logs said just before: the
	// leader with the highest term, and that term.
	Killed       uint64
	KilledAt     time.Time
	LeaderAtKill uint64
	TermAtKill   uint64
	// HighestTermAtKill is the highest term any replica logged before the kill, and
	// LeaderSteppedDown says the leader logged that it stopped leading before it.
	// Either means the replica taken for the leader may not have been leading.
	HighestTermAtKill uint64
	LeaderSteppedDown bool
	// The leader with the highest term logged after the kill, and when the first
	// leadership line after the kill at a higher term than TermAtKill was logged.
	LeaderAfter uint64
	TermAfter   uint64
	ElectedAt   time.Time
	// The replica stopped before the load and restarted after the kill, and how many
	// snapshots it said it installed after its restart.
	Lagging         uint64
	LaggingInstalls int
	// ReadBackLeader is the replica that led while the acknowledged assigns were sent
	// again: it must be the lagging one, so that the read-back is applied on the state
	// that replica built from its snapshot.
	ReadBackLeader uint64
	// ReadBack holds, for each acknowledged assign's key, the result of sending the
	// same request again after the run.
	ReadBack map[string]Op
}

// Report is the outcome of the checks.
type Report struct {
	Acknowledged, Unknown, Failed, Total int
	// Resume holds, for each client that made a call before the kill, the time from the
	// kill to the end of its first write that was started after the kill and answered
	// with a result. Unavailable is the longest of them: the time until every client
	// could write again. FirstAnswered is the shortest.
	Resume        map[int]time.Duration
	Unavailable   time.Duration
	FirstAnswered time.Duration
	// Election is the time from the kill to the new leader's first leadership line.
	Election time.Duration
	// LongestGap is the longest time between the ends of two consecutive writes
	// answered with a result (any code), over the whole run.
	LongestGap time.Duration
	// SinceLastWrite is the time from the last write answered before the kill to the
	// kill.
	SinceLastWrite time.Duration
	Problems       []string
}

// LoadWindow is how recently before the kill a write must have been answered, if none
// was in flight at the kill, for the kill to count as under load.
const LoadWindow = 200 * time.Millisecond

// Check checks a run.
func Check(run Run) Report {
	var r Report
	r.Total = len(run.Ops)
	problem := func(format string, args ...any) { r.Problems = append(r.Problems, fmt.Sprintf(format, args...)) }

	switch {
	case run.Killed == 0:
		problem("no replica was killed")
	case run.LeaderAtKill == 0:
		problem("no replica was known to lead when replica %d was killed", run.Killed)
	case run.Killed != run.LeaderAtKill:
		problem("the leader was not killed: replica %d was, and replica %d led at term %d", run.Killed, run.LeaderAtKill, run.TermAtKill)
	}
	if run.Killed != 0 && run.HighestTermAtKill < run.TermAtKill {
		problem("no replica logged reaching term %d before the kill: the term lines are missing", run.TermAtKill)
	}
	if run.HighestTermAtKill > run.TermAtKill {
		problem("an election at term %d had begun before the kill, past the leader's term %d", run.HighestTermAtKill, run.TermAtKill)
	}
	if run.LeaderSteppedDown {
		problem("replica %d had stopped leading before the kill", run.LeaderAtKill)
	}
	// Apart from which replica the test meant to kill: the cluster must have elected
	// another leader, at a higher term, after the kill.
	if run.Killed != 0 && (run.TermAfter <= run.TermAtKill || run.LeaderAfter == 0 || run.LeaderAfter == run.Killed || run.LeaderAfter == run.LeaderAtKill) {
		problem("no new leader after the kill: replica %d leads at term %d, against replica %d at term %d before it",
			run.LeaderAfter, run.TermAfter, run.LeaderAtKill, run.TermAtKill)
	}
	if run.Lagging == 0 {
		problem("no replica was left behind")
	} else if run.LaggingInstalls == 0 {
		problem("the lagging replica %d caught up without installing a snapshot", run.Lagging)
	}
	if run.ReadBackLeader != run.Lagging {
		problem("the read-back was served by replica %d, not by the lagging replica %d", run.ReadBackLeader, run.Lagging)
	}

	ops := slices.Clone(run.Ops)
	slices.SortStableFunc(ops, func(a, b Op) int { return a.End.Compare(b.End) })
	completed := map[string]bool{} // assignments whose complete was acknowledged
	for _, op := range ops {
		if op.Kind == "complete" && op.Outcome == OK {
			if op.Code == "OK" {
				completed[op.AssignmentID] = true
			} else {
				problem("the complete %s of an assignment the client held was refused: %s", op.Key, op.Code)
			}
		}
	}
	var last time.Time
	first := time.Time{}
	resumed := map[int]time.Time{} // each client's first write started after the kill and answered
	before := map[int]bool{}       // the clients that made a call before the kill
	for _, op := range ops {
		if !run.KilledAt.IsZero() && op.Start.Before(run.KilledAt) {
			before[op.Client] = true
		}
		switch op.Outcome {
		case OK:
			if !last.IsZero() && op.End.Sub(last) > r.LongestGap {
				r.LongestGap = op.End.Sub(last)
			}
			last = op.End
			if !run.KilledAt.IsZero() && !op.Start.Before(run.KilledAt) {
				if first.IsZero() {
					first = op.End
				}
				if _, ok := resumed[op.Client]; !ok {
					resumed[op.Client] = op.End
				}
			}
		case Unknown:
			r.Unknown++
		case Failed:
			r.Failed++
		}
		if op.Kind == "assign" && op.Outcome == OK && op.Code == "OK" && op.AssignmentID == "" {
			problem("the assign %s succeeded with no assignment", op.Key)
		}
		if !op.Acknowledged() {
			continue
		}
		r.Acknowledged++
		rb, ok := run.ReadBack[op.Key]
		switch {
		case !ok:
			problem("the acknowledged assign %s was not read back", op.Key)
		case rb.Outcome != OK || rb.Code != "OK" || !rb.Retried || rb.AssignmentID != op.AssignmentID || rb.Token != op.Token:
			problem("the acknowledged assign %s (assignment %s, token %d) was lost: sent again, it gave %+v", op.Key, op.AssignmentID, op.Token, rb)
		case rb.Current != op.AssignmentID:
			problem("the acknowledged assign %s: its assignment %s is gone (now %q)", op.Key, op.AssignmentID, rb.Current)
		case completed[op.AssignmentID] && rb.CurrentState != "COMPLETED":
			problem("the acknowledged complete of assignment %s was lost: it is %s", op.AssignmentID, rb.CurrentState)
		}
	}
	// Under load: a write was in flight at the kill, or one was answered just before it.
	if !run.KilledAt.IsZero() {
		inFlight := false
		var lastBefore time.Time
		for _, op := range ops {
			if op.Start.Before(run.KilledAt) && op.End.After(run.KilledAt) {
				inFlight = true
			}
			if op.Outcome == OK && op.End.Before(run.KilledAt) {
				lastBefore = op.End
			}
		}
		if !lastBefore.IsZero() {
			r.SinceLastWrite = run.KilledAt.Sub(lastBefore)
		}
		if !inFlight && (lastBefore.IsZero() || r.SinceLastWrite > LoadWindow) {
			problem("the kill was not under load: no write in flight, and none answered in the %v before it", LoadWindow)
		}
	}
	if !run.KilledAt.IsZero() {
		if first.IsZero() {
			problem("no write was answered after the kill")
		} else {
			r.FirstAnswered = first.Sub(run.KilledAt)
		}
		r.Resume = map[int]time.Duration{}
		clients := slices.Sorted(maps.Keys(before))
		for _, c := range clients {
			at, ok := resumed[c]
			if !ok {
				problem("client %d had no write answered after the kill", c)
				continue
			}
			r.Resume[c] = at.Sub(run.KilledAt)
			r.Unavailable = max(r.Unavailable, r.Resume[c])
		}
		// No write can be committed between the kill of the leader and the election of
		// the next one, so none started after the kill can be answered before it.
		if !run.ElectedAt.IsZero() {
			r.Election = run.ElectedAt.Sub(run.KilledAt)
			if !first.IsZero() && first.Before(run.ElectedAt) {
				problem("a write started after the kill was answered %v after it, before the new leader's line at %v", r.FirstAnswered, r.Election)
			}
		}
	}
	if r.Failed > 0 {
		problem("%d calls were refused with an error: none should be", r.Failed)
	}
	if r.Acknowledged == 0 {
		problem("no assignment was acknowledged: the run checked nothing")
	}
	return r
}
