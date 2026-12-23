package loadgen

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// AssignClient is the part of the assignment API that rides use.
type AssignClient interface {
	UpdateVehicle(ctx context.Context, in *pb.UpdateVehicleRequest, opts ...grpc.CallOption) (*pb.UpdateVehicleResponse, error)
	Assign(ctx context.Context, in *pb.AssignRequest, opts ...grpc.CallOption) (*pb.AssignResponse, error)
	Complete(ctx context.Context, in *pb.CompleteRequest, opts ...grpc.CallOption) (*pb.CompleteResponse, error)
}

// freeVehicle is a vehicle not in a ride, at the version its next assign must expect.
type freeVehicle struct {
	id      string
	version uint64
}

// Rides sends assignments, one ride each: it takes a free vehicle and assigns it to a new
// rider, with a new idempotency key. Once the assign is answered OK, the ride is
// completed at once, in the background, and the vehicle goes back to the free ones at
// the version the complete answered with. Only the assign is the measured request; the
// complete is counted, and its server time is in the server's metrics. Each ride is two
// commands to the group, the assign and the complete, and the completes are not bounded
// by the run's limit on assigns in flight: they compete with the assigns.
//
// A vehicle whose assign or complete failed, or was answered other than OK, leaves the
// free ones for good: its state is then unknown or not what the generator expects. An
// assign that finds no free vehicle is not sent, and fails as ErrNoFreeVehicle.
type Rides struct {
	client AssignClient
	prefix string // makes riders and keys unique to this run
	// completeTimeout bounds each complete, retries of the same key included.
	completeTimeout time.Duration
	free            chan freeVehicle
	next            atomic.Uint64
	completes       sync.WaitGroup

	noFree    atomic.Int64
	completed atomic.Int64
	mu        sync.Mutex
	failures  map[string]int64 // by what failed and how, e.g. "assign answered CONFLICT"
	// When each complete was answered OK, as the time since epoch (when SetUpVehicles
	// began): 8 bytes each and no pointers for the collector to scan, as a long run at a
	// high rate holds millions, and on the monotonic clock, so a step of the wall clock
	// moves no complete across the window's bounds.
	epoch  time.Time
	doneAt []time.Duration
}

// ErrNoFreeVehicle is an assign not sent because every vehicle was in a ride. It has
// the code FailedPrecondition, so that the recorder counts it as a failed request.
var ErrNoFreeVehicle = status.Error(codes.FailedPrecondition, "loadgen: no free vehicle; use more vehicles")

// SetUpVehicles registers n vehicles, named from prefix, as available, through client,
// with up to 32 updates in flight. Each update is tried until it is answered, or
// until ctx ends; each try has the next seq (1, 2, ...), because an update retried with
// the same seq after the first was applied would be answered STALE_SEQ. The last OK
// answer gives the vehicle's version: a try applied after a later one would be stale.
// It returns the rides that use them.
func SetUpVehicles(ctx context.Context, client AssignClient, n int, prefix string, completeTimeout time.Duration) (*Rides, error) {
	r := &Rides{client: client, prefix: prefix, completeTimeout: completeTimeout, free: make(chan freeVehicle, n), failures: map[string]int64{}, epoch: time.Now()}
	ids := make(chan int)
	errs := make(chan error, 32)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for i := range ids {
				id := fmt.Sprintf("%s-v%d", prefix, i)
				var seq uint64
				res, err := retryCall(ctx, func(ctx context.Context) (*pb.AssignmentResult, error) {
					seq++
					resp, err := client.UpdateVehicle(ctx, &pb.UpdateVehicleRequest{VehicleId: id, Seq: seq, Status: pb.SelfStatus_SELF_STATUS_AVAILABLE})
					return resp.GetResult(), err
				})
				switch {
				case err != nil:
					errs <- fmt.Errorf("setting up vehicle %s: %w", id, err)
					return
				case res.GetCode() != pb.ResultCode_RESULT_CODE_OK:
					errs <- fmt.Errorf("setting up vehicle %s: answered %v (%s); is it left from another run?", id, res.GetCode(), res.GetReason())
					return
				}
				r.free <- freeVehicle{id, res.GetVehicleVersion()}
			}
		})
	}
	var err error
send:
	for i := range n {
		select {
		case ids <- i:
		case err = <-errs:
			break send
		}
	}
	close(ids)
	wg.Wait()
	if err == nil {
		select {
		case err = <-errs:
		default:
		}
	}
	return r, err
}

// retryCall calls f with a 2 s deadline per try until it is answered or ctx ends,
// trying again on the codes that leave the outcome unknown (Unavailable,
// DeadlineExceeded and Canceled, as the API says): each try of f must be safe after an
// earlier one was applied, as a complete with the same key, or an update with a higher
// seq, is.
func retryCall(ctx context.Context, f func(context.Context) (*pb.AssignmentResult, error)) (*pb.AssignmentResult, error) {
	for {
		try, cancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := f(try)
		cancel()
		if err == nil {
			return res, nil
		}
		if c := status.Code(err); (c != codes.Unavailable && c != codes.DeadlineExceeded && c != codes.Canceled) || ctx.Err() != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Send makes one assign: the request a Stream measures.
func (r *Rides) Send(ctx context.Context) error {
	var v freeVehicle
	select {
	case v = <-r.free:
	default:
		r.noFree.Add(1)
		return ErrNoFreeVehicle
	}
	n := r.next.Add(1)
	resp, err := r.client.Assign(ctx, &pb.AssignRequest{
		VehicleId: v.id, ExpectedVersion: v.version,
		RiderId: fmt.Sprintf("%s-r%d", r.prefix, n), IdempotencyKey: fmt.Sprintf("%s-a%d", r.prefix, n),
	})
	if err != nil {
		r.fail("assign failed with " + status.Code(err).String())
		return err
	}
	res := resp.GetResult()
	if res.GetCode() != pb.ResultCode_RESULT_CODE_OK || res.GetAssignment().GetId() == "" {
		r.fail("assign answered " + res.GetCode().String())
		return status.Errorf(codes.Aborted, "loadgen: assign of %s answered %v (%s)", v.id, res.GetCode(), res.GetReason())
	}
	r.completes.Go(func() { r.complete(v.id, res.GetAssignment(), n) })
	return nil
}

// complete ends the ride of assignment a, retrying the same key, and frees its vehicle.
func (r *Rides) complete(vehicle string, a *pb.Assignment, n uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), r.completeTimeout)
	defer cancel()
	res, err := retryCall(ctx, func(ctx context.Context) (*pb.AssignmentResult, error) {
		resp, err := r.client.Complete(ctx, &pb.CompleteRequest{AssignmentId: a.GetId(), FencingToken: a.GetFencingToken(), IdempotencyKey: fmt.Sprintf("%s-c%d", r.prefix, n)})
		return resp.GetResult(), err
	})
	switch {
	case err != nil:
		r.fail("complete failed with " + status.Code(err).String())
	case res.GetCode() != pb.ResultCode_RESULT_CODE_OK:
		r.fail("complete answered " + res.GetCode().String())
	default:
		r.completed.Add(1)
		r.mu.Lock()
		r.doneAt = append(r.doneAt, time.Since(r.epoch))
		r.mu.Unlock()
		r.free <- freeVehicle{vehicle, res.GetVehicleVersion()}
	}
}

func (r *Rides) fail(what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures[what]++
}

// Wait waits up to d for the completes in flight, and says whether they all ended.
func (r *Rides) Wait(d time.Duration) bool {
	done := make(chan struct{})
	go func() { r.completes.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// RideReport is what happened to the rides of a run, warm-up included.
type RideReport struct {
	Vehicles      int              `json:"vehicles"`
	Assigned      uint64           `json:"assigns_sent"`
	Completed     int64            `json:"completed"`
	NoFreeVehicle int64            `json:"assigns_not_sent_no_free_vehicle"`
	Failures      map[string]int64 `json:"failures"`
	FreeAtEnd     int              `json:"vehicles_free_at_end"`
}

// Report says what happened to the rides. Call it after Wait.
func (r *Rides) Report() RideReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := make(map[string]int64, len(r.failures))
	for k, v := range r.failures {
		f[k] = v
	}
	return RideReport{Vehicles: cap(r.free), Assigned: r.next.Load(), Completed: r.completed.Load(),
		NoFreeVehicle: r.noFree.Load(), Failures: f, FreeAtEnd: len(r.free)}
}

// CompletedBetween counts the completes answered OK in [from, to). from and to must
// carry a monotonic clock reading (come from time.Now, maybe through Add; not through
// UTC, Round(0) or time.Date): without one, the bounds fall back to the wall clock.
func (r *Rides) CompletedBetween(from, to time.Time) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	lo, hi := from.Sub(r.epoch), to.Sub(r.epoch)
	var n int64
	for _, t := range r.doneAt {
		if t >= lo && t < hi {
			n++
		}
	}
	return n
}

// Problems lists what makes the rides' run unusable: an assign not sent for want of a
// free vehicle, a failed or refused assign or complete, or a vehicle that did not come
// back. A refused assign (CONFLICT) means the generator's idea of a vehicle's version
// was wrong, or the vehicle was not free: either way, the numbers don't count.
func (rep RideReport) Problems() []string {
	var out []string
	if rep.NoFreeVehicle > 0 {
		out = append(out, fmt.Sprintf("rides: %d assigns found no free vehicle; use more vehicles", rep.NoFreeVehicle))
	}
	keys := make([]string, 0, len(rep.Failures))
	for k := range rep.Failures {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, fmt.Sprintf("rides: %s %d times", k, rep.Failures[k]))
	}
	if rep.FreeAtEnd != rep.Vehicles {
		out = append(out, fmt.Sprintf("rides: %d of %d vehicles free at the end", rep.FreeAtEnd, rep.Vehicles))
	}
	return out
}
