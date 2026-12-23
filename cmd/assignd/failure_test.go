//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
		want string // a problem the checks must report; "" for none
	}{
		{"leader killed", failureMode{}, ""},
		{"known bad: the leader is never killed", failureMode{killFollower: true}, "the leader was not killed"},
		{"known bad: the lagging replica catches up from the log", failureMode{noSnapshots: true}, "caught up without installing a snapshot"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := runFailure(t, c.mode)
			rep := history.Check(run)
			t.Logf("%d ops: %d assignments acknowledged, %d outcomes unknown, %d refused; unavailable %v after the kill; longest gap %v; problems: %q",
				rep.Total, rep.Acknowledged, rep.Unknown, rep.Failed, rep.Unavailable, rep.LongestGap, rep.Problems)
			saveReport(t, c.name, run, rep)
			if c.want == "" {
				if len(rep.Problems) != 0 {
					t.Fatalf("problems: %q", rep.Problems)
				}
				return
			}
			if !strings.Contains(strings.Join(rep.Problems, "\n"), c.want) {
				t.Fatalf("the known-bad run was not flagged with %q: problems %q", c.want, rep.Problems)
			}
		})
	}
}

type failureMode struct {
	killFollower bool // kill a follower instead of the leader
	noSnapshots  bool // snapshots too rare for the lagging replica to need one
}

var leaderLine = regexp.MustCompile(`replica (\d+) is the leader at term (\d+)`)

// leaderOf returns the replica with the highest term among the leadership lines in the
// outputs of rs, and that term.
func leaderOf(rs []*replica) (id, term uint64) {
	for _, r := range rs {
		for _, m := range leaderLine.FindAllStringSubmatch(r.out.String(), -1) {
			i, _ := strconv.ParseUint(m[1], 10, 64)
			tm, _ := strconv.ParseUint(m[2], 10, 64)
			if tm > term {
				id, term = i, tm
			}
		}
	}
	return id, term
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
	return op
}

// cycle runs one client: on its own vehicle, assign then complete, again and again,
// until stop is closed. A call whose outcome is unknown is sent again with the same
// idempotency key until it has a result.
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

// runFailure runs the test once and returns what the checks need.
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
	waitFor(t, "a leader", 15*time.Second, func() bool { id, _ := leaderOf(rs); return id != 0 })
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
	lead, _ := leaderOf(rs)
	var lag, other *replica
	for _, r := range rs {
		switch {
		case r.id == lead:
		case lag == nil:
			lag = r
		default:
			other = r
		}
	}
	if err := lag.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	lag.wait(t, 15*time.Second)
	live := []*replica{}
	for _, r := range rs {
		if r != lag {
			live = append(live, r)
		}
	}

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

	time.Sleep(1500 * time.Millisecond)
	run := history.Run{Lagging: lag.id}
	run.LeaderAtKill, run.TermAtKill = leaderOf(live)
	victim := rs[run.LeaderAtKill-1]
	if mode.killFollower {
		victim = other
	}
	run.Killed, run.KilledAt = victim.id, time.Now()
	if err := victim.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	victim.wait(t, 5*time.Second)
	if mode.killFollower {
		// Without the follower, the leader has no majority until the lagging one is back.
		time.Sleep(500 * time.Millisecond)
	} else {
		time.Sleep(2 * time.Second)
	}

	// The lagging replica restarts; it is far behind a compacted log.
	lag.start(t, flags...)
	installed := func() int { return strings.Count(lag.out.String(), "installed a snapshot at index") }
	if mode.noSnapshots {
		time.Sleep(3 * time.Second)
	} else {
		waitFor(t, "the lagging replica's snapshot", 20*time.Second, func() bool { return installed() > 0 })
		time.Sleep(500 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	run.LaggingInstalls = installed()
	survivors := []*replica{}
	for _, r := range rs {
		if r != victim {
			survivors = append(survivors, r)
		}
	}
	run.LeaderAfter, run.TermAfter = leaderOf(survivors)
	run.Ops = rec.Ops()

	// The lagging replica now serves the read-back. The third replica is killed, and the
	// killed one comes back from its disk. Only the lagging replica holds the entries
	// written after the kill, so it must win the election; every acknowledged assign is
	// then sent again and applied on the state it built from its snapshot.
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
	pair := []*replica{lag, victim}
	waitFor(t, "a leader for the read-back", 20*time.Second, func() bool { _, tm := leaderOf(pair); return tm > run.TermAfter })
	run.ReadBackLeader, _ = leaderOf(pair)

	// Every acknowledged assignment, sent again with its key.
	run.ReadBack = map[string]history.Op{}
	for _, op := range run.Ops {
		if !op.Acknowledged() {
			continue
		}
		v, _ := s.reqs.Load(op.Key)
		req := v.(*geov1.AssignRequest)
		res := retry(t, func(ctx context.Context) (*geov1.AssignResponse, error) {
			r, err := s.client().Assign(ctx, req)
			if err != nil {
				s.rotate()
			}
			return r, err
		})
		run.ReadBack[op.Key] = resultOp(history.Op{Kind: "assign", Key: op.Key, Outcome: history.OK}, res.GetResult())
	}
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
	file := filepath.Join(dir, strings.NewReplacer(" ", "-", ":", "").Replace(name)+".json")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
