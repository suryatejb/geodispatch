//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/check/linear"
	"github.com/suryatejb/geodispatch/internal/raftnode"
)

// afterEachKill is how long the load stays on after each kill in
// TestContendedHistoryIsLinearizable, counted from the kill: the test replicas' longest
// election timeout (twice their election ticks), after which a follower that heard nothing
// from a killed leader has started an election, and twice the worst stall seen on CI
// (worstStall) more. The timeout is counted in ticks, and a stalled replica counts its
// ticks late, so in wall time the election can come later than the timeout; the margin
// covers a stall as long as worstStall on the way, twice over. At a shorter wait, the last
// kill, if of the leader, could end the run before the election, and the run would show no
// failover; and an earlier one could be followed by the next kill just as the election
// came, with every try just failed on the replica killed and in its pause (run b4 in the
// notes).
const afterEachKill = 2*testReplicaElectionTicks*testReplicaTick + 2*worstStall

// maxPauseAfterFailure bounds the pause after a failed try in calls.do.
const maxPauseAfterFailure = 110 * time.Millisecond

// The kills leave time for an election, and the run still ends within a lease: every
// assignment is made with a 30 s lease, which the model leaves out. The run is the 1.5 s
// before the kills, the three kills' waits, and the last tries' 1 s deadline with the
// pause after a failed one (under maxPauseAfterFailure).
func TestTheKillsLeaveTimeForAnElection(t *testing.T) {
	if longest := 2 * testReplicaElectionTicks * testReplicaTick; afterEachKill < longest+2*worstStall {
		t.Fatalf("the load stays on for %v after each kill, under the test replicas' longest election timeout (%v) and twice the worst stall seen on CI (%v)", afterEachKill, longest, worstStall)
	}
	if run := 1500*time.Millisecond + 3*afterEachKill + time.Second + maxPauseAfterFailure; run >= 30*time.Second {
		t.Fatalf("the kills and the last tries take %v, as long as a lease", run)
	}
}

// Six clients compete for two vehicles on three replicas, as processes on 127.0.0.1,
// while each replica in turn is killed (SIGKILL) and restarted. Every call is recorded,
// and Porcupine must find the history linearizable against check/linear's model of a
// vehicle. The outline's planted bug for this check, an assign that skips the version
// check, is planted in the state machine by the PR's fault run, and must make this test
// fail.
func TestContendedHistoryIsLinearizable(t *testing.T) {
	const clients, vehicles = 6, 2
	rs := group(t, 3)
	for _, r := range rs {
		r.start(t, "-new")
	}
	var cs []geov1.AssignmentServiceClient
	for _, r := range rs {
		cs = append(cs, r.client(t))
	}
	rec := &calls{}
	versions := make([]uint64, vehicles)
	for v := range vehicles {
		res := rec.do(0, cs, call{Call: linear.Call{Kind: linear.Register, Vehicle: fmt.Sprintf("v%d", v)}}, nil)
		// STALE_SEQ: an earlier try with no result registered it.
		if res == nil || (res.GetCode() != geov1.ResultCode_RESULT_CODE_OK && res.GetCode() != geov1.ResultCode_RESULT_CODE_STALE_SEQ) {
			t.Fatalf("registering vehicle %d: %v", v, res)
		}
		versions[v] = res.GetVehicleVersion()
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var once sync.Once
	halt := func() { once.Do(func() { close(stop) }); wg.Wait() }
	t.Cleanup(halt) // also when the test stops early
	began := time.Now()
	for c := 1; c <= clients; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := (c - 1) % vehicles
			compete(t, rec, cs, c, fmt.Sprintf("v%d", v), versions[v], stop)
		}()
	}
	// Each replica is killed in turn, so one of the kills is likely to hit the leader,
	// and calls in flight then may be committed with no answer: the retries the model's
	// retry rules are for. The run must show that the leader changed (checked below).
	time.Sleep(1500 * time.Millisecond)
	rec.mu.Lock()
	rec.down, rec.changed = 0, 0 // a try before the replicas listen finds one down too: count from here
	rec.mu.Unlock()
	var kills []time.Time
	for _, r := range rs {
		killed := time.Now()
		kills = append(kills, killed)
		if err := r.cmd.Process.Signal(syscall.SIGKILL); err != nil {
			r.failedKill(t, err)
		}
		r.wait(t, 5*time.Second)
		time.Sleep(time.Second)
		r.start(t)
		// Before the next kill, or the end of the run, a kill of the leader has to have
		// led to an election, which comes only after a follower's election timeout.
		time.Sleep(max(1500*time.Millisecond, afterEachKill-time.Since(killed)))
	}
	stopped := time.Now()
	halt()
	// Leases are not modelled: an expiry inside the run would show up as an illegal
	// history. Every assignment of the run is made after began, with a 30 s lease.
	took := time.Since(began)
	if took >= 30*time.Second {
		t.Fatalf("the run took %v, as long as a lease: an expiry could be in it", took)
	}
	history := rec.all()
	var assigned, conflicts, unknown, retried, stale int
	for _, c := range history {
		if c.Result.Code == "NOT_FOUND" {
			// Merge's rule for refusals assumes none (see linear.Merge).
			t.Fatalf("a NOT_FOUND result: %+v", c)
		}
		switch {
		case c.Unknown:
			unknown++
		case c.Kind == linear.Assign && c.Result.Code == "OK" && !c.Result.Retried:
			assigned++
		case c.Result.Retried:
			retried++
		case c.Kind == linear.Assign && c.Result.Code == "CONFLICT":
			conflicts++
		case c.Kind == linear.Complete && (c.Result.Code == "STALE_TOKEN" || c.Result.Code == "NOT_ACTIVE"):
			stale++
		}
	}
	open := 0
	for _, c := range linear.Merge(history) {
		if c.Unknown {
			open++
		}
	}
	t.Logf("after merging the tries of each key, %d calls have no result", open)
	if dir := os.Getenv("GEODISPATCH_LINEAR_OUT"); dir != "" {
		// Times are written as wall-clock times, without the monotonic reading the
		// check uses; the file is for reading, not for checking again.
		b, err := json.Marshal(history)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "history.json"), b, 0o644)
		}
		if err != nil {
			t.Error(err)
		}
	}
	checking := time.Now()
	res, info := linear.Check(history, 20*time.Second) // a history that fails to settle in 20 s fails the test
	t.Logf("%d calls in %v: %d assignments, %d conflicts, %d with no result, %d answered as retries, %d completes refused for a stale token or a finished assignment; Porcupine: %s in %v",
		len(history), took.Round(time.Millisecond), assigned, conflicts, unknown, retried, stale, res, time.Since(checking).Round(time.Millisecond))
	if dir := os.Getenv("GEODISPATCH_LINEAR_OUT"); dir != "" {
		if err := porcupine.VisualizePath(linear.Model, info, filepath.Join(dir, "history.html")); err != nil {
			t.Error(err)
		}
	}
	// An illegal history is reported first: the counts below say whether the run was
	// fit to check, which matters only once it has passed.
	if res == porcupine.Illegal {
		t.Fatalf("the history is %s: not linearizable", res)
	}
	// After each kill the load stayed on for afterEachKill, until the next kill or the end
	// of the load: long enough for an election, if the kill was of the leader.
	for i, k := range kills {
		next := stopped
		if i+1 < len(kills) {
			next = kills[i+1]
		}
		if d := next.Sub(k); d < afterEachKill {
			t.Fatalf("the load stayed on for %v after kill %d, not the %v an election needs", d.Round(time.Millisecond), i+1, afterEachKill)
		}
	}
	// The kills must have hit calls: some try must have found its replica down. (A try
	// can fail without a kill too: a proposal the replica dropped is UNAVAILABLE as
	// well, but its message is the replica's own.)
	rec.mu.Lock()
	down, changed := rec.down, rec.changed
	rec.mu.Unlock()
	t.Logf("%d tries found a replica down; %d saw the leader or the term change", down, changed)
	if down == 0 {
		t.Fatal("no try found a replica down: the kills hit no call")
	}
	// The leader or the term must have changed, as a client sees it: a replica that was
	// running answered a try that the change left with no outcome. (A restarted
	// follower that starts an election changes the term too, so this shows a change,
	// not that a kill of the leader caused it.)
	if changed == 0 {
		t.Fatal("no try saw the leader or the term change: the run did not fail over")
	}
	// The rules for retries and for stale tokens must have been exercised.
	if retried == 0 || stale == 0 {
		t.Fatalf("%d calls answered as retries and %d completes refused for a stale token or a finished assignment: both must be above zero", retried, stale)
	}
	// A history without contention would prove little: riders must have lost races.
	if assigned < 20 || conflicts < 20 {
		t.Fatalf("too little contention to check: %d assignments, %d conflicts", assigned, conflicts)
	}
	if res != porcupine.Ok {
		t.Fatalf("Porcupine did not finish in 20 s (%s), with %d calls left open after merging", res, open)
	}
}

// call is a call to make: what is recorded, and the assignment ID a complete names.
type call struct {
	linear.Call
	assignment string
}

// calls records calls from several goroutines.
type calls struct {
	mu   sync.Mutex
	cs   []linear.Call
	pick map[int]int // the replica each client last had a result from
	down int         // tries since the kills began that could not reach their replica
	// changed counts tries since the kills began that a running replica answered with
	// "the leader changed; the proposal's outcome is unknown".
	changed int
}

func (r *calls) all() []linear.Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]linear.Call(nil), r.cs...)
}

// do makes the call through one replica after another until one gives a result, or
// until stop is closed; each try is recorded. Any error leaves the try's outcome
// unknown, which can only make the check more lenient, never wrongly strict.
func (r *calls) do(client int, cs []geov1.AssignmentServiceClient, c call, stop <-chan struct{}) *geov1.AssignmentResult {
	c.Client = client
	deadline := time.Now().Add(20 * time.Second)
	r.mu.Lock()
	i := r.pick[client]
	r.mu.Unlock()
	// After a failed try, the next goes to one of the other replicas at random. Stepping
	// to the next one in turn herds the clients: the tries that fail together, at a kill
	// or at their deadline, all move on together, so all six end up waiting on one
	// replica, and a change of leader or term on another one meets no try (seen in the
	// notes' runs). This and the random pause below make a miss less likely, not
	// impossible: see the notes.
	step := func() int {
		if len(cs) < 2 {
			return 1
		}
		return 1 + rand.IntN(len(cs)-1)
	}
	for ; time.Now().Before(deadline); i += step() {
		select {
		case <-stop:
			return nil
		default:
		}
		cl := cs[i%len(cs)]
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		c.Start = time.Now()
		var res *geov1.AssignmentResult
		var err error
		switch c.Kind {
		case linear.Register:
			var out *geov1.UpdateVehicleResponse
			out, err = cl.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: c.Vehicle, Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
			res = out.GetResult()
		case linear.Assign:
			var out *geov1.AssignResponse
			out, err = cl.Assign(ctx, &geov1.AssignRequest{VehicleId: c.Vehicle, ExpectedVersion: c.Expected, RiderId: fmt.Sprintf("r%d", client), IdempotencyKey: c.Key})
			res = out.GetResult()
		case linear.Complete:
			var out *geov1.CompleteResponse
			out, err = cl.Complete(ctx, &geov1.CompleteRequest{AssignmentId: c.assignment, FencingToken: c.Token, IdempotencyKey: c.Key})
			res = out.GetResult()
		}
		cancel()
		c.End = time.Now()
		c.Unknown = err != nil
		c.Result = linear.Result{}
		if err == nil {
			c.Result = linear.Result{Code: strings.TrimPrefix(res.GetCode().String(), "RESULT_CODE_"), Version: res.GetVehicleVersion(),
				Token: res.GetAssignment().GetFencingToken(), Retried: res.GetRetried()}
		}
		r.mu.Lock()
		r.cs = append(r.cs, c.Call)
		if st, ok := status.FromError(err); err != nil && ok && st.Code() == codes.Unavailable && !strings.HasPrefix(st.Message(), "raftnode:") {
			r.down++
		}
		if st, ok := status.FromError(err); err != nil && ok && st.Code() == codes.Unavailable && strings.Contains(st.Message(), raftnode.ErrOutcomeUnknown.Error()) {
			r.changed++
		}
		if r.pick == nil {
			r.pick = map[int]int{}
		}
		r.pick[client] = i
		r.mu.Unlock()
		if err == nil {
			return res
		}
		// A random pause, under maxPauseAfterFailure, so that tries that failed together,
		// at a kill or at their deadline, do not start and end together from then on: in
		// step, they can all be between tries, or all just past their deadline, when a
		// change comes. Added after runs in which as few as 1 try saw a change (see the
		// notes).
		time.Sleep(10*time.Millisecond + rand.N(maxPauseAfterFailure-10*time.Millisecond))
	}
	return nil
}

// compete runs one rider: assign the vehicle at the version last seen; on a conflict,
// take the version from the result and try again with a new key; on success, complete.
// Some rounds also send calls again on purpose, so that the history holds answers that
// the service gives only to retries and to stale tokens: after every fourth round's
// assign, the same assign again (it must come back marked as a retry); after every
// fourth round's complete, the same complete again, and a complete with the token just
// used, under a new key (STALE_TOKEN or NOT_ACTIVE).
func compete(t *testing.T, rec *calls, cs []geov1.AssignmentServiceClient, client int, vehicle string, version uint64, stop <-chan struct{}) {
	quit := func(what string) {
		select {
		case <-stop:
		default:
			t.Errorf("rider %d: no result for %s within 20 s", client, what)
		}
	}
	for n := 1; ; n++ {
		assign := call{Call: linear.Call{Kind: linear.Assign, Vehicle: vehicle, Key: fmt.Sprintf("c%d-a%d", client, n), Expected: version}}
		res := rec.do(client, cs, assign, stop)
		if res == nil {
			quit("an assign")
			return
		}
		version = res.GetVehicleVersion()
		if res.GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		a := res.GetAssignment()
		if n%4 == 0 && rec.do(client, cs, assign, stop) == nil {
			quit("an assign sent again")
			return
		}
		complete := call{Call: linear.Call{Kind: linear.Complete, Vehicle: vehicle, Key: fmt.Sprintf("c%d-c%d", client, n), Token: a.GetFencingToken()},
			assignment: a.GetId()}
		done := rec.do(client, cs, complete, stop)
		if done == nil {
			quit("a complete")
			return
		}
		version = done.GetVehicleVersion()
		if n%4 == 1 {
			stale := complete
			stale.Key = fmt.Sprintf("c%d-s%d", client, n)
			if rec.do(client, cs, complete, stop) == nil || rec.do(client, cs, stale, stop) == nil {
				quit("a complete sent again")
				return
			}
		}
	}
}
