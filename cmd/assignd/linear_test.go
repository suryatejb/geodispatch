//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/check/linear"
)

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
	for c := 1; c <= clients; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := (c - 1) % vehicles
			compete(rec, cs, c, fmt.Sprintf("v%d", v), versions[v], stop)
		}()
	}
	// Leadership moves only when the leader goes, so one of the three kills hits the
	// leader (unless an election happens on its own in between), and calls in flight
	// then may be committed with no answer: the retries the model's retry rules are for.
	time.Sleep(1500 * time.Millisecond)
	for _, r := range rs {
		if err := r.cmd.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		r.wait(t, 5*time.Second)
		time.Sleep(time.Second)
		r.start(t)
		time.Sleep(1500 * time.Millisecond)
	}
	halt()

	history := rec.all()
	var assigned, conflicts, unknown, retried int
	for _, c := range history {
		switch {
		case c.Unknown:
			unknown++
		case c.Kind == linear.Assign && c.Result.Code == "OK" && !c.Result.Retried:
			assigned++
		case c.Result.Retried:
			retried++
		case c.Kind == linear.Assign && c.Result.Code == "CONFLICT":
			conflicts++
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
	res, info := linear.Check(history, 20*time.Second) // a history that fails to settle in 20 s fails the test
	t.Logf("%d calls: %d assignments, %d conflicts, %d with no result, %d answered as retries; Porcupine: %s",
		len(history), assigned, conflicts, unknown, retried, res)
	if dir := os.Getenv("GEODISPATCH_LINEAR_OUT"); dir != "" {
		if err := porcupine.VisualizePath(linear.Model, info, filepath.Join(dir, "history.html")); err != nil {
			t.Error(err)
		}
	}
	if res == porcupine.Illegal {
		t.Fatalf("the history is %s: not linearizable", res)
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
	for ; time.Now().Before(deadline); i++ {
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
		if r.pick == nil {
			r.pick = map[int]int{}
		}
		r.pick[client] = i
		r.mu.Unlock()
		if err == nil {
			return res
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}

// compete runs one rider: assign the vehicle at the version last seen; on a conflict,
// take the version from the result and try again with a new key; on success, complete.
func compete(rec *calls, cs []geov1.AssignmentServiceClient, client int, vehicle string, version uint64, stop <-chan struct{}) {
	for n := 1; ; n++ {
		res := rec.do(client, cs, call{Call: linear.Call{Kind: linear.Assign, Vehicle: vehicle, Key: fmt.Sprintf("c%d-a%d", client, n), Expected: version}}, stop)
		if res == nil {
			return
		}
		version = res.GetVehicleVersion()
		if res.GetCode() != geov1.ResultCode_RESULT_CODE_OK {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		a := res.GetAssignment()
		done := rec.do(client, cs, call{Call: linear.Call{Kind: linear.Complete, Vehicle: vehicle, Key: fmt.Sprintf("c%d-c%d", client, n), Token: a.GetFencingToken()},
			assignment: a.GetId()}, stop)
		if done == nil {
			return
		}
		version = done.GetVehicleVersion()
	}
}
