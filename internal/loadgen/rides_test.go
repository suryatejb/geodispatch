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

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// fakeAssign keeps vehicles as the assignment service does, as far as rides need: an
// assign must expect the vehicle's version and find it available; a complete must name
// the active assignment and its token; each changes the version. Keys are not kept:
// rides never repeat one unless a call fails, and the tests here make calls fail only
// before they reach the state.
type fakeAssign struct {
	mu          sync.Mutex
	vehicles    map[string]*fakeVehicle
	assignments map[string]string // assignment ID to vehicle ID, while active
	nextID      int
	keys        map[string]int // idempotency keys seen, with how often
	// Hooks, each nil for none: an error before the state is touched.
	updateErr, assignErr, completeErr func() error
	// holdAssign and holdComplete, if set, are waited on by every assign or complete
	// before it answers.
	holdAssign, holdComplete chan struct{}
	maxInRide                int // the most vehicles in a ride at once
}

type fakeVehicle struct {
	version  uint64
	inRide   bool
	token    uint64
	assigned string
}

func newFakeAssign() *fakeAssign {
	return &fakeAssign{vehicles: map[string]*fakeVehicle{}, assignments: map[string]string{}, keys: map[string]int{}}
}

func (f *fakeAssign) UpdateVehicle(_ context.Context, in *pb.UpdateVehicleRequest, _ ...grpc.CallOption) (*pb.UpdateVehicleResponse, error) {
	if f.updateErr != nil {
		if err := f.updateErr(); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.vehicles[in.GetVehicleId()]; ok {
		return &pb.UpdateVehicleResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_STALE_SEQ, Reason: "seq not above the last"}}, nil
	}
	f.vehicles[in.GetVehicleId()] = &fakeVehicle{version: 1}
	return &pb.UpdateVehicleResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_OK, VehicleVersion: 1}}, nil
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
	f.keys[in.GetIdempotencyKey()]++
	v, ok := f.vehicles[in.GetVehicleId()]
	if !ok || v.inRide || v.version != in.GetExpectedVersion() {
		return &pb.AssignResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_CONFLICT}}, nil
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
	return &pb.AssignResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_OK, VehicleVersion: v.version,
		Assignment: &pb.Assignment{Id: id, VehicleId: in.GetVehicleId(), RiderId: in.GetRiderId(), FencingToken: v.token}}}, nil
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
	f.keys[in.GetIdempotencyKey()]++
	vid, ok := f.assignments[in.GetAssignmentId()]
	if !ok {
		return &pb.CompleteResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_NOT_FOUND}}, nil
	}
	v := f.vehicles[vid]
	if v.token != in.GetFencingToken() {
		return &pb.CompleteResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_STALE_TOKEN}}, nil
	}
	delete(f.assignments, in.GetAssignmentId())
	v.inRide, v.assigned = false, ""
	v.version++
	return &pb.CompleteResponse{Result: &pb.AssignmentResult{Code: pb.ResultCode_RESULT_CODE_OK, VehicleVersion: v.version}}, nil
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
// free vehicle for 10 s gives up with an error, so a broken pool fails the test
// instead of hanging it.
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
	wg.Wait()
	if !r.Wait(5 * time.Second) {
		t.Fatal("completes still running after 5 s")
	}
	rep := r.Report()
	t.Logf("%+v; at most %d vehicles in a ride at once", rep, f.maxInRide)
	if len(errs) > 0 || rep.Completed != 400 || len(rep.Failures) != 0 || rep.FreeAtEnd != 4 {
		t.Fatalf("errors %v; report %+v: want 400 rides completed, no failure, 4 vehicles free", errs[:min(len(errs), 3)], rep)
	}
	for k, n := range f.keys {
		if n != 1 {
			t.Fatalf("key %s used %d times", k, n)
		}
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
	time.Sleep(50 * time.Millisecond) // the first assign holds the only vehicle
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

// Setting up retries an update that may not have reached the service, and refuses a
// vehicle that already exists (another run's).
func TestSetUpVehicles(t *testing.T) {
	f := newFakeAssign()
	fails := 2
	var mu sync.Mutex
	f.updateErr = func() error {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 {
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
