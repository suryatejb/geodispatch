package history

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func at(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

// good is a run that passes: replica 1 led at term 2 and was killed at 1,000 ms;
// replica 2 leads at term 3; replica 3 installed a snapshot; two assignments were
// acknowledged and read back; writes stopped from 900 ms to 1,400 ms.
func good() Run {
	ops := []Op{
		{Kind: "assign", Key: "a", Start: at(0), End: at(10), Outcome: OK, Code: "OK", AssignmentID: "x1", Token: 1},
		{Kind: "complete", Key: "c", Start: at(20), End: at(900), Outcome: OK, Code: "OK", AssignmentID: "x1", Token: 1},
		{Kind: "assign", Key: "b", Start: at(950), End: at(1200), Outcome: Unknown},
		{Kind: "update", Start: at(1100), End: at(1400), Outcome: OK, Code: "OK"},
		{Kind: "assign", Key: "d", Start: at(1300), End: at(1500), Outcome: OK, Code: "OK", AssignmentID: "x2", Token: 2},
		{Kind: "assign", Key: "e", Start: at(1600), End: at(1610), Outcome: OK, Code: "CONFLICT"},
	}
	return Run{
		Ops: ops, Killed: 1, KilledAt: at(1000), LeaderAtKill: 1, TermAtKill: 2, HighestTermAtKill: 2, LeaderAfter: 2, TermAfter: 3, ElectedAt: at(1250),
		Lagging: 3, LaggingInstalls: 1, ReadBackLeader: 3,
		ReadBack: map[string]Op{
			"a": {Outcome: OK, Code: "OK", AssignmentID: "x1", Token: 1, Retried: true, Current: "x1", CurrentState: "COMPLETED"},
			"d": {Outcome: OK, Code: "OK", AssignmentID: "x2", Token: 2, Retried: true, Current: "x2", CurrentState: "ACTIVE"},
		},
	}
}

func TestAGoodRunPasses(t *testing.T) {
	r := Check(good())
	if len(r.Problems) != 0 {
		t.Fatalf("problems: %v", r.Problems)
	}
	if r.Acknowledged != 2 || r.Unknown != 1 || r.Total != 6 {
		t.Errorf("counted %+v", r)
	}
	if r.Unavailable != 400*time.Millisecond { // the update started at 1,100 and ended at 1,400
		t.Errorf("unavailable %v, want 400ms", r.Unavailable)
	}
	if r.LongestGap != 890*time.Millisecond { // from the assign at 10 to the complete at 900
		t.Errorf("longest gap %v, want 890ms", r.LongestGap)
	}
	if r.Election != 250*time.Millisecond || r.FirstAnswered != 400*time.Millisecond || r.Resume[0] != 400*time.Millisecond {
		t.Errorf("election %v, first answered %v, resume %v; want 250ms, 400ms, client 0 at 400ms", r.Election, r.FirstAnswered, r.Resume)
	}
}

// The outage lasts until every client that was writing before the kill has had a write
// started after it answered; one that never resumes is a problem.
func TestEveryClientMustResume(t *testing.T) {
	run := good()
	run.Ops = append(run.Ops,
		Op{Client: 1, Kind: "update", Start: at(500), End: at(510), Outcome: OK, Code: "OK"},
		Op{Client: 1, Kind: "update", Start: at(1010), End: at(1900), Outcome: OK, Code: "OK"},
		Op{Client: 2, Kind: "update", Start: at(990), End: at(1300), Outcome: Unknown},
	)
	r := Check(run)
	if r.Unavailable != 900*time.Millisecond || r.FirstAnswered != 400*time.Millisecond {
		t.Errorf("unavailable %v, first answered %v; want 900ms (client 1), 400ms", r.Unavailable, r.FirstAnswered)
	}
	if r.Resume[0] != 400*time.Millisecond || r.Resume[1] != 900*time.Millisecond {
		t.Errorf("resume %v", r.Resume)
	}
	if want := "client 2 had no write answered after the kill"; !slices.Contains(r.Problems, want) || len(r.Problems) != 1 {
		t.Errorf("problems %q, want only %q", r.Problems, want)
	}
	// A client that only started after the kill does not count as stopped by it.
	run = good()
	run.Ops = append(run.Ops, Op{Client: 3, Kind: "update", Start: at(1700), End: at(1710), Outcome: Unknown})
	if r := Check(run); len(r.Problems) != 0 {
		t.Errorf("a client that began after the kill: problems %q", r.Problems)
	}
}

// No write started after the kill can be answered before the new leader is elected.
func TestAWriteAnsweredBeforeTheElectionIsFlagged(t *testing.T) {
	run := good()
	run.ElectedAt = at(1450)
	r := Check(run)
	if len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "before the new leader's line") {
		t.Errorf("problems %q", r.Problems)
	}
	run.ElectedAt = at(1400) // answered at the same instant: not before
	if r := Check(run); len(r.Problems) != 0 {
		t.Errorf("answered as the leader was elected: problems %q", r.Problems)
	}
}

// Only a write that got a result ends the outage: one with no result, or refused, does
// not, even when it started after the kill.
func TestOnlyAnAnsweredWriteEndsTheOutage(t *testing.T) {
	for _, o := range []Outcome{Unknown, Failed} {
		run := good()
		run.Ops = append(run.Ops, Op{Kind: "assign", Key: "z", Start: at(1050), End: at(1060), Outcome: o})
		if r := Check(run); r.Unavailable != 400*time.Millisecond {
			t.Errorf("with a write %v at 1,050 ms: unavailable %v, want 400ms", o, r.Unavailable)
		}
	}
}

// Check does not rely on the operations being in order.
func TestCheckSortsTheOperations(t *testing.T) {
	run := good()
	slices.Reverse(run.Ops)
	r := Check(run)
	if len(r.Problems) != 0 || r.Unavailable != 400*time.Millisecond || r.LongestGap != 890*time.Millisecond {
		t.Fatalf("reversed: %+v", r)
	}
}

// Each known-bad run is flagged, with the reason.
func TestKnownBadRunsAreFlagged(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Run)
		says string
	}{
		{"the leader is never killed", func(r *Run) { r.Killed = 3 }, "the leader was not killed"},
		{"nothing is killed", func(r *Run) { r.Killed = 0 }, "no replica was killed"},
		{"no new leader", func(r *Run) { r.TermAfter, r.LeaderAfter = 2, 1 }, "no new leader after the kill"},
		{"the killed replica leads again", func(r *Run) { r.LeaderAfter = 1 }, "no new leader after the kill"},
		{"no leader after the kill", func(r *Run) { r.LeaderAfter = 0 }, "no new leader after the kill"},
		{"a follower killed, the old leader re-elected", func(r *Run) { r.Killed, r.LeaderAfter = 3, 1 }, "no new leader after the kill"},
		{"no leader known at the kill", func(r *Run) { r.LeaderAtKill = 0 }, "no replica was known to lead"},
		{"an election begun before the kill", func(r *Run) { r.HighestTermAtKill = 3 }, "an election at term 3 had begun before the kill"},
		{"no load at the kill", func(r *Run) { r.Ops = append(r.Ops[:2:2], r.Ops[3:]...); r.Ops[1].End = at(700) }, "the kill was not under load"},
		{"the term lines missing", func(r *Run) { r.HighestTermAtKill = 0 }, "the term lines are missing"},
		{"the leader stepped down before the kill", func(r *Run) { r.LeaderSteppedDown = true }, "replica 1 had stopped leading before the kill"},
		{"a read-back refused", func(r *Run) { rb := r.ReadBack["d"]; rb.Code = "CONFLICT"; r.ReadBack["d"] = rb }, "the acknowledged assign d"},
		{"a success with no assignment", func(r *Run) { r.Ops[4].AssignmentID = "" }, "the assign d succeeded with no assignment"},
		{"another assignment, same token", func(r *Run) { rb := r.ReadBack["d"]; rb.AssignmentID = "x9"; r.ReadBack["d"] = rb }, "the acknowledged assign d"},
		{"the assignment itself gone", func(r *Run) { rb := r.ReadBack["d"]; rb.Current = ""; r.ReadBack["d"] = rb }, "its assignment x2 is gone"},
		{"a completion lost", func(r *Run) { rb := r.ReadBack["a"]; rb.CurrentState = "ACTIVE"; r.ReadBack["a"] = rb }, "complete of assignment x1 was lost"},
		{"a complete refused", func(r *Run) { r.Ops[1].Code = "NOT_FOUND" }, "the complete c of an assignment the client held was refused"},
		{"a call refused with an error", func(r *Run) { r.Ops[2].Outcome = Failed }, "1 calls were refused with an error"},
		{"a new leader at the same term", func(r *Run) { r.TermAfter = 2 }, "no new leader after the kill"},
		{"the replica catches up from the log", func(r *Run) { r.LaggingInstalls = 0 }, "caught up without installing a snapshot"},
		{"no replica left behind", func(r *Run) { r.Lagging = 0 }, "no replica was left behind"},
		{"the read-back served by another replica", func(r *Run) { r.ReadBackLeader = 2 }, "not by the lagging replica 3"},
		{"no leader for the read-back", func(r *Run) { r.ReadBackLeader = 0 }, "served by replica 0"},
		{"an acknowledgement not read back", func(r *Run) { delete(r.ReadBack, "d") }, "the acknowledged assign d was not read back"},
		{"an acknowledgement applied afresh", func(r *Run) { r.ReadBack["d"] = Op{Outcome: OK, Code: "OK", AssignmentID: "x3", Token: 3} }, "the acknowledged assign d"},
		{"the same assignment, not retried", func(r *Run) { rb := r.ReadBack["d"]; rb.Retried = false; r.ReadBack["d"] = rb }, "was lost"},
		{"another fencing token", func(r *Run) { rb := r.ReadBack["a"]; rb.Token = 9; r.ReadBack["a"] = rb }, "the acknowledged assign a"},
		{"the read-back's outcome unknown", func(r *Run) { rb := r.ReadBack["a"]; rb.Outcome = Unknown; r.ReadBack["a"] = rb }, "was lost"},
		{"no write after the kill", func(r *Run) { r.Ops = r.Ops[:3] }, "no write was answered after the kill"},
		{"nothing acknowledged", func(r *Run) { r.Ops = r.Ops[1:4] }, "no assignment was acknowledged"},
	} {
		run := good()
		c.edit(&run)
		r := Check(run)
		if !strings.Contains(strings.Join(r.Problems, "\n"), c.says) {
			t.Errorf("%s: problems %q, want one saying %q", c.name, r.Problems, c.says)
		}
	}
}

// A write started before the kill but answered after it doesn't end the outage.
func TestOnlyAWriteStartedAfterTheKillEndsTheOutage(t *testing.T) {
	run := good()
	run.Ops = append(run.Ops[:2:2], Op{Kind: "update", Start: at(990), End: at(1050), Outcome: OK, Code: "OK"}, run.Ops[3], run.Ops[4])
	if r := Check(run); r.Unavailable != 400*time.Millisecond {
		t.Errorf("unavailable %v, want 400ms (the update started before the kill does not count)", r.Unavailable)
	}
}

func TestRecorderSortsByEnd(t *testing.T) {
	var rec Recorder
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); rec.Add(Op{Client: i, End: at(50 - i)}) }()
	}
	wg.Wait()
	ops := rec.Ops()
	if len(ops) != 50 {
		t.Fatalf("%d ops", len(ops))
	}
	for i := 1; i < len(ops); i++ {
		if ops[i].End.Before(ops[i-1].End) {
			t.Fatalf("op %d ends before op %d", i, i-1)
		}
	}
}
