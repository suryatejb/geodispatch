package loadgen

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// fakeAssign keeps vehicles the way the API describes the service, as far as rides
// need, not as the service is built: an update must have a seq above the vehicle's
// last; an assign must expect the vehicle's version and find it available; a complete
// must name the active assignment and its token; each changes the version. An assign or
// complete with a key seen before gets the first result again, with retried set. Two
// things differ from the API, and rides depends on neither: a retried result leaves
// current (the assignment as it is now) unset, as rides never reads it; and a refused
// call's result is kept by its key too, which the API leaves unsaid, as rides never
// sends a refused call again.
type fakeAssign struct {
	mu          sync.Mutex
	vehicles    map[string]*fakeVehicle
	assignments map[string]string // assignment ID to vehicle ID, while active
	nextID      int
	keys        map[string]int                  // idempotency keys seen, with how often
	results     map[string]*pb.AssignmentResult // each key's first result
	// Hooks, each nil for none: an error before the state is touched.
	updateErr, assignErr, completeErr func() error
	// Hooks, each nil for none: if it says so, the call is applied and its answer
	// lost (Unavailable).
	updateLost, completeLost func(id string) bool
	// holdAssign and holdComplete, if set, are waited on by every assign or complete
	// before it answers.
	holdAssign, holdComplete chan struct{}
	maxInRide                int // the most vehicles in a ride at once
}

type fakeVehicle struct {
	seq      uint64
	version  uint64
	inRide   bool
	token    uint64
	assigned string
}

func newFakeAssign() *fakeAssign {
	return &fakeAssign{vehicles: map[string]*fakeVehicle{}, assignments: map[string]string{}, keys: map[string]int{}, results: map[string]*pb.AssignmentResult{}}
}

var errLost = status.Error(codes.Unavailable, "the answer was lost")

// replay returns key's first result, with retried set, if key was seen; f.mu is held.
func (f *fakeAssign) replay(key string) *pb.AssignmentResult {
	f.keys[key]++
	if res, ok := f.results[key]; ok {
		res = proto.CloneOf(res)
		res.Retried = true
		return res
	}
	return nil
}

func (f *fakeAssign) UpdateVehicle(_ context.Context, in *pb.UpdateVehicleRequest, _ ...grpc.CallOption) (*pb.UpdateVehicleResponse, error) {
	if f.updateErr != nil {
		if err := f.updateErr(); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.vehicles[in.GetVehicleId()]
	switch {
	case ok && in.GetSeq() <= v.seq:
		return &pb.UpdateVehicleResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_STALE_SEQ, Reason: "seq not above the last"}}, nil
	case ok:
		v.seq = in.GetSeq()
		v.version++
	default:
		v = &fakeVehicle{seq: in.GetSeq(), version: 1}
		f.vehicles[in.GetVehicleId()] = v
	}
	if f.updateLost != nil && f.updateLost(in.GetVehicleId()) {
		return nil, errLost
	}
	return &pb.UpdateVehicleResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_OK, VehicleVersion: v.version}}, nil
}

func (f *fakeAssign) Assign(_ context.Context, in *pb.AssignRequest, _ ...grpc.CallOption) (*pb.AssignResponse, error) {
	if f.assignErr != nil {
		if err := f.assignErr(); err != nil {
			return nil, err
		}
	}
	if f.holdAssign != nil {
		<-f.holdAssign
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if res := f.replay(in.GetIdempotencyKey()); res != nil {
		return &pb.AssignResponse{Result: res}, nil
	}
	v, ok := f.vehicles[in.GetVehicleId()]
	if !ok || v.inRide || v.version != in.GetExpectedVersion() {
		res := &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_CONFLICT}
		f.results[in.GetIdempotencyKey()] = res
		return &pb.AssignResponse{Result: res}, nil
	}
	f.nextID++
	id := fmt.Sprintf("a%d", f.nextID)
	v.inRide, v.token, v.assigned = true, v.token+1, id
	v.version++
	f.assignments[id] = in.GetVehicleId()
	inRide := 0
	for _, v := range f.vehicles {
		if v.inRide {
			inRide++
		}
	}
	f.maxInRide = max(f.maxInRide, inRide)
	res := &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_OK, VehicleVersion: v.version,
		Assignment: &pb.Assignment{Id: id, VehicleId: in.GetVehicleId(), RiderId: in.GetRiderId(), FencingToken: v.token}}
	f.results[in.GetIdempotencyKey()] = res
	return &pb.AssignResponse{Result: res}, nil
}

func (f *fakeAssign) Complete(_ context.Context, in *pb.CompleteRequest, _ ...grpc.CallOption) (*pb.CompleteResponse, error) {
	if f.completeErr != nil {
		if err := f.completeErr(); err != nil {
			return nil, err
		}
	}
	if f.holdComplete != nil {
		<-f.holdComplete
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := in.GetIdempotencyKey()
	if res := f.replay(key); res != nil {
		return &pb.CompleteResponse{Result: res}, nil
	}
	vid, ok := f.assignments[in.GetAssignmentId()]
	if !ok {
		res := &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_NOT_FOUND}
		f.results[key] = res
		return &pb.CompleteResponse{Result: res}, nil
	}
	v := f.vehicles[vid]
	if v.token != in.GetFencingToken() {
		res := &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_STALE_TOKEN}
		f.results[key] = res
		return &pb.CompleteResponse{Result: res}, nil
	}
	delete(f.assignments, in.GetAssignmentId())
	v.inRide, v.assigned = false, ""
	v.version++
	res := &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_OK, VehicleVersion: v.version}
	f.results[key] = res
	if f.completeLost != nil && f.completeLost(vid) {
		return nil, errLost
	}
	return &pb.CompleteResponse{Result: res}, nil
}

func setUp(t *testing.T, f *fakeAssign, n int) *Rides {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := SetUpVehicles(ctx, f, n, "run1", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Many rides on few vehicles: each assign expects the version its vehicle is at, no
// vehicle is in two rides at once, every ride is completed, and every vehicle is free
// at the end; every key is new. Completes are held until an assign has found every
// vehicle in a ride, so the run always has a wait for a free vehicle, however the
// senders are scheduled; after 5 s they are let go anyway, and a sender that finds no
// free vehicle for 10 s gives up with an error, and the senders get 30 s in all, so a
// broken pool fails the test instead of hanging it.
func TestRidesKeepEachVehicleInOneRide(t *testing.T) {
	f := newFakeAssign()
	r := setUp(t, f, 4)
	f.holdComplete = make(chan struct{})
	var release sync.Once
	time.AfterFunc(5*time.Second, func() { release.Do(func() { close(f.holdComplete) }) })
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for range 400 {
		wg.Go(func() {
			giveUp := time.Now().Add(10 * time.Second)
			for {
				err := r.Send(context.Background())
				if errors.Is(err, ErrNoFreeVehicle) && time.Now().After(giveUp) {
					err = errors.New("no free vehicle for 10 s")
				} else if errors.Is(err, ErrNoFreeVehicle) {
					release.Do(func() { close(f.holdComplete) })
					time.Sleep(time.Millisecond) // all in a ride: try again
					continue
				}
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
				return
			}
		})
	}
	sent := make(chan struct{})
	go func() { wg.Wait(); close(sent) }()
	select {
	case <-sent:
	case <-time.After(30 * time.Second): // a sender stuck on a full pool, say
		t.Fatal("senders still running after 30 s")
	}
	if !r.Wait(5 * time.Second) {
		t.Fatal("completes still running after 5 s")
	}
	rep := r.Report()
	t.Logf("%+v; at most %d vehicles in a ride at once", rep, f.maxInRide)
	// The keys first: a key used again makes the rides fail too, and the failure should
	// name the cause.
	for k, n := range f.keys {
		if n != 1 {
			t.Fatalf("key %s used %d times", k, n)
		}
	}
	if len(errs) > 0 || rep.Completed != 400 || len(rep.Failures) != 0 || rep.FreeAtEnd != 4 {
		t.Fatalf("errors %v; report %+v: want 400 rides completed, no failure, 4 vehicles free", errs[:min(len(errs), 3)], rep)
	}
	if len(f.keys) != 800 {
		t.Fatalf("%d keys, want 800 (an assign and a complete for each ride)", len(f.keys))
	}
	// The pool is not the fake: the only problem left is the waits for a free vehicle.
	if p := rep.Problems(); len(p) != 1 || rep.NoFreeVehicle == 0 {
		t.Fatalf("problems %q; want only the assigns that found no free vehicle (%d)", p, rep.NoFreeVehicle)
	}
}

// An assign with every vehicle in a ride is not sent: it fails as ErrNoFreeVehicle, a
// FailedPrecondition, and the run is unusable.
func TestRidesWithoutAFreeVehicle(t *testing.T) {
	f := newFakeAssign()
	r := setUp(t, f, 1)
	f.holdAssign = make(chan struct{})
	first := make(chan error, 1)
	go func() { first <- r.Send(context.Background()) }()
	for deadline := time.Now().Add(5 * time.Second); len(r.free) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first assign did not take the only vehicle in 5 s")
		}
	}
	if err := r.Send(context.Background()); !errors.Is(err, ErrNoFreeVehicle) || status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("second assign: %v, want ErrNoFreeVehicle", err)
	}
	close(f.holdAssign)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	r.Wait(5 * time.Second)
	rep := r.Report()
	if rep.NoFreeVehicle != 1 || rep.Completed != 1 || rep.FreeAtEnd != 1 || !slices.ContainsFunc(rep.Problems(), func(p string) bool { return p == "rides: 1 assigns found no free vehicle; use more vehicles" }) {
		t.Fatalf("report %+v, problems %q", rep, rep.Problems())
	}
}

// A failed assign or complete is counted by what failed and how, and its vehicle does
// not come back; a refused assign is too.
func TestRidesCountFailures(t *testing.T) {
	f := newFakeAssign()
	r := setUp(t, f, 3)
	f.assignErr = func() error { f.assignErr = nil; return status.Error(codes.Unavailable, "no leader") }
	if err := r.Send(context.Background()); status.Code(err) != codes.Unavailable {
		t.Fatalf("assign: %v, want Unavailable", err)
	}
	f.completeErr = func() error { return status.Error(codes.Internal, "broken") }
	if err := r.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.Wait(5 * time.Second)
	f.completeErr = nil
	// The last vehicle, refused: the fake is told it is in a ride already.
	f.mu.Lock()
	for _, v := range f.vehicles {
		if !v.inRide {
			v.inRide = true
		}
	}
	f.mu.Unlock()
	if err := r.Send(context.Background()); status.Code(err) != codes.Aborted {
		t.Fatalf("refused assign: %v, want Aborted", err)
	}
	rep := r.Report()
	want := map[string]int64{"assign failed with Unavailable": 1, "complete failed with Internal": 1, "assign answered RESULT_CODE_CONFLICT": 1}
	if fmt.Sprint(rep.Failures) != fmt.Sprint(want) || rep.FreeAtEnd != 0 || rep.Completed != 0 {
		t.Fatalf("report %+v, want failures %v, none free, none completed", rep, want)
	}
	if p := rep.Problems(); len(p) != 4 {
		t.Fatalf("problems %q, want the 3 failures and the vehicles not back", p)
	}
}

// Setting up retries an update that may not have reached the service (Canceled, then
// Unavailable), and refuses a vehicle that already exists (another run's).
func TestSetUpVehicles(t *testing.T) {
	f := newFakeAssign()
	fails := 2
	var mu sync.Mutex
	f.updateErr = func() error {
		mu.Lock()
		defer mu.Unlock()
		switch fails {
		case 2:
			fails--
			return status.Error(codes.Canceled, "the leader's forward was cut")
		case 1:
			fails--
			return status.Error(codes.Unavailable, "no leader yet")
		}
		return nil
	}
	r := setUp(t, f, 50)
	if len(r.free) != 50 || len(f.vehicles) != 50 {
		t.Fatalf("%d free, %d in the service, want 50", len(r.free), len(f.vehicles))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := SetUpVehicles(ctx, f, 50, "run1", time.Second); err == nil {
		t.Fatal("vehicles left from another run were taken")
	}
	f.updateErr = func() error { return status.Error(codes.InvalidArgument, "bad") }
	if _, err := SetUpVehicles(ctx, f, 5, "run2", time.Second); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("an update refused for good: %v, want InvalidArgument", err)
	}
}

// An update applied whose answer was lost is retried with the next seq, not refused as
// stale, and each vehicle starts at the version its last update left it at.
func TestSetUpVehiclesAfterALostReply(t *testing.T) {
	f := newFakeAssign()
	lost := map[string]bool{}
	f.updateLost = func(id string) bool { // the first update of each vehicle; f.mu is held
		if lost[id] {
			return false
		}
		lost[id] = true
		return true
	}
	r := setUp(t, f, 20)
	if len(r.free) != 20 {
		t.Fatalf("%d vehicles free, want 20", len(r.free))
	}
	for range 20 {
		v := <-r.free
		if want := f.vehicles[v.id].version; v.version != want {
			t.Fatalf("vehicle %s free at version %d, want %d", v.id, v.version, want)
		}
		r.free <- v
	}
}

// A complete applied whose answer was lost is retried with the same key, so the retry
// gets the first result, and the vehicle comes back at the version that result gives:
// the next assign of it is accepted.
func TestRidesRetryACompleteWithItsKey(t *testing.T) {
	f := newFakeAssign()
	r := setUp(t, f, 1)
	var once sync.Once
	f.completeLost = func(string) bool { lost := false; once.Do(func() { lost = true }); return lost }
	start := time.Now()
	var mid time.Time // between the first ride's complete and the second's
	for i := range 2 {
		if err := r.Send(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !r.Wait(5 * time.Second) {
			t.Fatal("complete still running after 5 s")
		}
		if i == 0 {
			// mid must come after the first complete's time: on a clock that advances in
			// coarse steps, a read just after it can give the same time. (None recorded:
			// the checks below say so.)
			var first time.Duration
			r.mu.Lock()
			for _, d := range r.doneAt {
				first = max(first, d)
			}
			r.mu.Unlock()
			for deadline := time.Now().Add(5 * time.Second); time.Since(r.epoch) <= first; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the first complete, recorded %v after setup began, still ahead of the clock after 5 s", first)
				}
			}
			mid = time.Now()
		}
	}
	rep := r.Report()
	if rep.Completed != 2 || len(rep.Failures) != 0 || rep.FreeAtEnd != 1 {
		t.Fatalf("report %+v: want 2 rides completed, no failure, the vehicle free", rep)
	}
	if n := f.keys["run1-c1"]; n != 2 {
		t.Fatalf("the first complete's key was sent %d times, want 2 (the try and its retry)", n)
	}
	if n, after := r.CompletedBetween(start, time.Now().Add(time.Second)), r.CompletedBetween(time.Now().Add(time.Second), time.Now().Add(time.Hour)); n != 2 || after != 0 {
		t.Fatalf("completes counted in the run's time: %d, after it: %d; want 2 and 0", n, after)
	}
	// Each bound counts: the window [from, to) takes the complete inside it alone.
	if first, second := r.CompletedBetween(start, mid), r.CompletedBetween(mid, time.Now().Add(time.Second)); first != 1 || second != 1 {
		t.Fatalf("completes counted before the second ride: %d, from it on: %d; want 1 and 1", first, second)
	}
}
