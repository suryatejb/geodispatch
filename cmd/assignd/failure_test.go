//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/check/history"
)

// The Phase 1 failure test: three replicas as processes on 127.0.0.1. One follower is
// stopped; clients run assign and complete cycles, recorded; the leader is killed
// (SIGKILL) under load; the load goes on; the stopped follower restarts and must catch
// up from a snapshot, the leader having compacted its log. Then every acknowledged
// assignment is sent again with its idempotency key and must come back as the same
// assignment, and the write unavailability is measured. check/history checks the run.
//
// The two known-bad runs are run for real, and the checks must flag each: one where the
// "kill" hits the other follower, so the leader is never killed; one where snapshots
// are so rare that the lagging replica catches up from the log.
func TestFailureLeaderKilledUnderLoad(t *testing.T) {
	for _, c := range []struct {
		name string
		mode failureMode
		want []string // the problems the checks must report; none for a good run
	}{
		{"leader killed", failureMode{}, nil},
		{"known bad: the leader is never killed", failureMode{killFollower: true}, []string{"the leader was not killed", "no new leader after the kill"}},
		{"known bad: the lagging replica catches up from the log", failureMode{noSnapshots: true}, []string{"caught up without installing a snapshot"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := runFailure(t, c.mode)
			rep := history.Check(run)
			t.Logf("%d ops: %d assignments acknowledged, %d outcomes unknown, %d refused; unavailable %v after the kill; longest gap %v; problems: %q",
				rep.Total, rep.Acknowledged, rep.Unknown, rep.Failed, rep.Unavailable, rep.LongestGap, rep.Problems)
			saveReport(t, c.name, run, rep)
			if c.want == nil && len(rep.Problems) != 0 {
				t.Fatalf("problems: %q", rep.Problems)
			}
			// A known-bad run must be flagged with exactly its own problems: flagged for
			// another reason as well, it would show nothing about these checks.
			for _, w := range c.want {
				if !strings.Contains(strings.Join(rep.Problems, "\n"), w) {
					t.Errorf("the known-bad run was not flagged with %q: problems %q", w, rep.Problems)
				}
			}
			for _, p := range rep.Problems {
				if !slices.ContainsFunc(c.want, func(w string) bool { return strings.Contains(p, w) }) {
					t.Errorf("the run was also flagged with %q", p)
				}
			}
		})
	}
}

type failureMode struct {
	killFollower bool // kill a follower instead of the leader
	noSnapshots  bool // snapshots too rare for the lagging replica to need one
}

// A leadership line, with the time the replica logged it (log.Lmicroseconds).
var leaderLine = regexp.MustCompile(`(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) replica (\d+) is the leader at term (\d+)\n`)

// leaderBetween returns the replica with the highest term among the leadership lines
// that rs logged after from and before to, and that term; 0, 0 if there are none.
func leaderBetween(t *testing.T, rs []*replica, from, to time.Time) (id, term uint64) {
	t.Helper()
	for _, r := range rs {
		for _, m := range leaderLine.FindAllStringSubmatch(r.out.String(), -1) {
			at, err := time.ParseInLocation("2006/01/02 15:04:05.000000", m[1], time.Local)
			if err != nil {
				t.Fatalf("replica %d: %q: %v", r.id, m[0], err)
			}
			i, err1 := strconv.ParseUint(m[2], 10, 64)
			tm, err2 := strconv.ParseUint(m[3], 10, 64)
			if err1 != nil || err2 != nil {
				t.Fatalf("replica %d: %q", r.id, m[0])
			}
			if at.After(from) && at.Before(to) && tm > term {
				id, term = i, tm
			}
		}
	}
	return id, term
}

var termLine = regexp.MustCompile(`(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) replica (\d+) is at term (\d+)\n`)

var stepDownLine = regexp.MustCompile(`(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) replica (\d+) is no longer the leader at term (\d+)\n`)

// logged returns, for the lines of rs that match re, the time each was logged, its
// replica and its term.
func logged(t *testing.T, rs []*replica, re *regexp.Regexp) (lines []struct {
	at       time.Time
	id, term uint64
}) {
	t.Helper()
	for _, r := range rs {
		for _, m := range re.FindAllStringSubmatch(r.out.String(), -1) {
			at, err := time.ParseInLocation("2006/01/02 15:04:05.000000", m[1], time.Local)
			id, err1 := strconv.ParseUint(m[2], 10, 64)
			tm, err2 := strconv.ParseUint(m[3], 10, 64)
			if err != nil || err1 != nil || err2 != nil {
				t.Fatalf("replica %d: %q", r.id, m[0])
			}
			lines = append(lines, struct {
				at       time.Time
				id, term uint64
			}{at, id, tm})
		}
	}
	return lines
}

// leaderNow is the replica with the highest term among every leadership line so far.
func leaderNow(t *testing.T, rs []*replica) (id, term uint64) {
	t.Helper()
	return leaderBetween(t, rs, time.Time{}, time.Now().Add(time.Second))
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// shard sends each call to one replica, and moves to the next when a call's outcome is
// unknown or refused for want of a leader.
type shard struct {
	mu   sync.Mutex
	cs   []geov1.AssignmentServiceClient
	next int
	reqs sync.Map // idempotency key -> *geov1.AssignRequest, to send each again as it was
}

func (s *shard) client() geov1.AssignmentServiceClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cs[s.next%len(s.cs)]
}

func (s *shard) rotate() {
	s.mu.Lock()
	s.next++
	s.mu.Unlock()
}

// outcome sorts an error from a call: nil is OK; UNAVAILABLE, DEADLINE_EXCEEDED,
// CANCELED and UNKNOWN leave the outcome open; anything else is a refusal.
func outcome(err error) history.Outcome {
	switch status.Code(err) {
	case codes.OK:
		return history.OK
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.Unknown:
		return history.Unknown
	default:
		return history.Failed
	}
}

func resultOp(op history.Op, res *geov1.AssignmentResult) history.Op {
	op.Code = strings.TrimPrefix(res.GetCode().String(), "RESULT_CODE_")
	op.AssignmentID = res.GetAssignment().GetId()
	op.Token = res.GetAssignment().GetFencingToken()
	op.Retried = res.GetRetried()
	op.Current = res.GetCurrent().GetId()
	op.CurrentState = strings.TrimPrefix(res.GetCurrent().GetState().String(), "ASSIGNMENT_STATE_")
	return op
}

// cycle runs one client: on its own vehicle, assign then complete, again and again,
// until stop is closed. A call whose outcome is unknown is sent again with the same
// idempotency key until it has a result; a call refused with an error stops the client
// (the checks report it).
func cycle(s *shard, rec *history.Recorder, client int, vehicle string, version uint64, stop <-chan struct{}) {
	n := 0
	call := func(kind, key string, f func(ctx context.Context, c geov1.AssignmentServiceClient) (*geov1.AssignmentResult, error)) *geov1.AssignmentResult {
		for {
			select {
			case <-stop:
				return nil
			default:
			}
			op := history.Op{Client: client, Kind: kind, Vehicle: vehicle, Key: key, Start: time.Now()}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			res, err := f(ctx, s.client())
			cancel()
			op.End, op.Outcome = time.Now(), outcome(err)
			if err == nil {
				op = resultOp(op, res)
			}
			rec.Add(op)
			if err == nil {
				return res
			}
			if op.Outcome == history.Failed {
				return nil
			}
			s.rotate()
			time.Sleep(10 * time.Millisecond)
		}
	}
	for {
		n++
		key := fmt.Sprintf("c%d-a%d", client, n)
		req := &geov1.AssignRequest{VehicleId: vehicle, ExpectedVersion: version, RiderId: fmt.Sprintf("r%d", client), IdempotencyKey: key}
		s.reqs.Store(key, req)
		res := call("assign", key, func(ctx context.Context, c geov1.AssignmentServiceClient) (*geov1.AssignmentResult, error) {
			r, err := c.Assign(ctx, req)
			return r.GetResult(), err
		})
		if res == nil {
			return
		}
		if v := res.GetVehicleVersion(); v != 0 {
			version = v
		}
		if res.GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			continue // a conflict: the version is now the vehicle's, try again
		}
		a := res.GetAssignment()
		ckey := fmt.Sprintf("c%d-c%d", client, n)
		res = call("complete", ckey, func(ctx context.Context, c geov1.AssignmentServiceClient) (*geov1.AssignmentResult, error) {
			r, err := c.Complete(ctx, &geov1.CompleteRequest{AssignmentId: a.GetId(), FencingToken: a.GetFencingToken(), IdempotencyKey: ckey})
			return r.GetResult(), err
		})
		if res == nil {
			return
		}
		if v := res.GetVehicleVersion(); v != 0 {
			version = v
		}
	}
}

// runFailure runs the test once and returns what the checks need. The order: a
// follower stops; under load, the leader compacts its log; the follower restarts and
// must catch up from a snapshot while the leader still runs. Then, with all three
// replicas running, the leader is killed, and the load goes on: the time to the first
// answered write is the failover. Last, the lagging replica is made to serve the
// read-back.
func runFailure(t *testing.T, mode failureMode) history.Run {
	const clients = 4
	snapEvery := "20"
	if mode.noSnapshots {
		snapEvery = "1000000"
	}
	flags := []string{"-snapshot-every", snapEvery, "-keep-entries", "5"}
	rs := group(t, 3)
	for _, r := range rs {
		r.start(t, append([]string{"-new"}, flags...)...)
	}
	waitFor(t, "a leader", 15*time.Second, func() bool { id, _ := leaderNow(t, rs); return id != 0 })
	s := &shard{}
	for _, r := range rs {
		s.cs = append(s.cs, r.client(t))
	}

	// The vehicles, one per client.
	versions := make([]uint64, clients)
	for i := range clients {
		upd := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
			return s.client().UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: fmt.Sprintf("v%d", i), Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
		})
		if upd.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			t.Fatalf("registering vehicle %d: %v", i, upd)
		}
		versions[i] = upd.GetResult().GetVehicleVersion()
	}

	// A follower stops: it will lag behind.
	lead, _ := leaderNow(t, rs)
	var lag *replica
	for _, r := range rs {
		if r.id != lead && lag == nil {
			lag = r
		}
	}
	if err := lag.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	lag.wait(t, 15*time.Second)

	rec := &history.Recorder{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cycle(s, rec, i, fmt.Sprintf("v%d", i), versions[i], stop)
		}()
	}
	defer func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		wg.Wait()
	}()

	// Under load, the leader snapshots and compacts; then the follower restarts, far
	// behind, and catches up while the leader runs.
	time.Sleep(1500 * time.Millisecond)
	lag.start(t, flags...)
	installed := func() int { return strings.Count(lag.out.String(), "installed a snapshot at index") }
	if mode.noSnapshots {
		time.Sleep(2 * time.Second)
	} else {
		waitFor(t, "the lagging replica's snapshot", 20*time.Second, func() bool { return installed() > 0 })
	}
	time.Sleep(500 * time.Millisecond)
	// The lagging replica has caught up: it answers a write, which it does only once it
	// has applied that write's entry, and every entry before it, on its own state.
	lagClient := lag.client(t)
	spare := retry(t, func(ctx context.Context) (*geov1.UpdateVehicleResponse, error) {
		return lagClient.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "spare", Seq: 1, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
	})
	if spare.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_OK {
		t.Fatalf("the lagging replica's write before the kill: %v", spare)
	}

	// All three run. The leader is killed: in the known-bad run, the follower that
	// did not lag instead.
	run := history.Run{Lagging: lag.id}
	run.LeaderAtKill, run.TermAtKill = leaderNow(t, rs)
	if run.LeaderAtKill == 0 || run.LeaderAtKill == lag.id {
		t.Fatalf("before the kill, replica %d leads: the run needs a leader other than the lagging replica %d", run.LeaderAtKill, lag.id)
	}
	victim := rs[run.LeaderAtKill-1]
	if mode.killFollower {
		for _, r := range rs {
			if r != lag && r.id != run.LeaderAtKill {
				victim = r
			}
		}
	}
	if err := victim.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// Taken after the signal: once it is sent, the process does not run again, so no
	// write it answers can end the outage.
	run.Killed, run.KilledAt = victim.id, time.Now()
	victim.wait(t, 5*time.Second)
	time.Sleep(2 * time.Second)
	close(stop)
	wg.Wait()
	// The log lines are read only now: a line logged just before the kill may still have
	// been on its way through the pipe at the kill. The victim's output is complete once
	// it has exited, and the others have had seconds to arrive. The leader before the
	// kill is read again: if a newer one shows up, the run is judged against it, and the
	// check that the leader was killed fails.
	if id, term := leaderBetween(t, rs, time.Time{}, run.KilledAt); id != run.LeaderAtKill || term != run.TermAtKill {
		run.LeaderAtKill, run.TermAtKill = id, term
	}
	// Was the leader still leading? No replica may have logged a higher term, and the
	// leader must not have logged stepping down, before the kill.
	for _, l := range logged(t, rs, termLine) {
		if l.at.Before(run.KilledAt) && l.term > run.HighestTermAtKill {
			run.HighestTermAtKill = l.term
		}
	}
	for _, l := range logged(t, rs, stepDownLine) {
		if l.id == run.LeaderAtKill && l.term >= run.TermAtKill && l.at.Before(run.KilledAt) {
			run.LeaderSteppedDown = true
		}
	}
	run.LaggingInstalls = installed()
	// A leadership line after the kill, from any replica: the new leader.
	run.LeaderAfter, run.TermAfter = leaderBetween(t, rs, run.KilledAt, time.Now().Add(time.Second))
	run.Ops = rec.Ops()

	// The lagging replica now serves the read-back. The third replica is killed, and the
	// killed one comes back from its disk. Every write committed after the kill was on
	// both replicas left, so only the lagging one holds them all, and it must win the
	// election; every acknowledged assign is then sent again and applied on the state it
	// built from its snapshot.
	var third *replica
	for _, r := range rs {
		if r != lag && r != victim {
			third = r
		}
	}
	if err := third.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	third.wait(t, 5*time.Second)
	victim.start(t, flags...)

	// Every acknowledged assignment, sent again with its key, to the lagging replica
	// only: a replica answers with the result of applying the command on its own state
	// machine, so these answers come from the state it built from its snapshot.
	run.ReadBack = map[string]history.Op{}
	for _, op := range run.Ops {
		if !op.Acknowledged() {
			continue
		}
		v, _ := s.reqs.Load(op.Key)
		req := v.(*geov1.AssignRequest)
		res := retry(t, func(ctx context.Context) (*geov1.AssignResponse, error) { return lagClient.Assign(ctx, req) })
		run.ReadBack[op.Key] = resultOp(history.Op{Kind: "assign", Key: op.Key, Outcome: history.OK}, res.GetResult())
	}
	// Who served it: the highest term logged by the two replicas running. The lagging
	// replica may have led since the kill without logging again, so this is taken over
	// every line, once the read-back has been answered.
	run.ReadBackLeader, _ = leaderNow(t, []*replica{lag, victim})
	return run
}

// saveReport writes the run's summary where GEODISPATCH_FAILURE_OUT names, if set: the
// evidence of a run.
func saveReport(t *testing.T, name string, run history.Run, rep history.Report) {
	dir := os.Getenv("GEODISPATCH_FAILURE_OUT")
	if dir == "" {
		return
	}
	b, err := json.MarshalIndent(struct {
		Name                      string
		Killed, LeaderAtKill      uint64
		TermAtKill                uint64
		LeaderAfter, TermAfter    uint64
		Lagging                   uint64
		LaggingInstalls           int
		Report                    history.Report
		UnavailableMs, LongestGap float64
	}{name, run.Killed, run.LeaderAtKill, run.TermAtKill, run.LeaderAfter, run.TermAfter, run.Lagging, run.LaggingInstalls, rep,
		float64(rep.Unavailable) / 1e6, float64(rep.LongestGap) / 1e6}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, strings.NewReplacer(" ", "-", ":", "").Replace(name))
	if err := os.WriteFile(base+".json", b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Every operation, in milliseconds from the kill: what a failover chart is drawn from.
	var csv strings.Builder
	csv.WriteString("client,kind,key,start_ms,end_ms,outcome,code\n")
	ms := func(at time.Time) float64 { return float64(at.Sub(run.KilledAt).Microseconds()) / 1000 }
	for _, op := range run.Ops {
		fmt.Fprintf(&csv, "%d,%s,%s,%.3f,%.3f,%d,%s\n", op.Client, op.Kind, op.Key, ms(op.Start), ms(op.End), op.Outcome, op.Code)
	}
	if err := os.WriteFile(base+".csv", []byte(csv.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The failure test relies on the step-down line: a leader that loses its majority
// (CheckQuorum) must log that it stopped leading. Both followers are killed, and the
// leader must say so within a few election timeouts.
func TestStepDownIsLogged(t *testing.T) {
	rs := group(t, 3)
	for _, r := range rs {
		r.start(t, "-new")
	}
	waitFor(t, "a leader", 15*time.Second, func() bool { id, _ := leaderNow(t, rs); return id != 0 })
	lead, term := leaderNow(t, rs)
	before := time.Now()
	for _, r := range rs {
		if r.id != lead {
			if err := r.cmd.Process.Signal(syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			r.wait(t, 5*time.Second)
		}
	}
	waitFor(t, "the leader's step-down line", 10*time.Second, func() bool {
		for _, l := range logged(t, rs[lead-1:lead], stepDownLine) {
			if l.id == lead && l.term >= term && l.at.After(before) {
				return true
			}
		}
		return false
	})
}
