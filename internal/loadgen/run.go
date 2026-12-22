package loadgen

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
)

// Stream is one kind of request: its schedule, how to send one, and what was measured.
type Stream struct {
	Name     string
	Offsets  []time.Duration
	Send     func(ctx context.Context) error
	Recorder *Recorder

	result            Result
	scheduledMeasured int
	sentMeasured      atomic.Int64
}

// RunConfig is the timing of a run.
type RunConfig struct {
	Start  time.Time
	Length time.Duration // the whole run, warm-up included
	Warmup time.Duration // requests scheduled before Start+Warmup are not measured
	// RequestTimeout is each request's deadline, from when it is sent.
	RequestTimeout time.Duration
	// Drain is how long to wait for replies once the last request is sent. Requests still
	// running then are cancelled and recorded as unfinished. Main makes it longer than
	// RequestTimeout, so that normally every request has ended by its own deadline first.
	Drain       time.Duration
	MaxInFlight int // per stream
}

// Run drives the streams side by side from Start until Start+Length and records the
// requests scheduled at or after Start+Warmup: every one of them, sent or not, answered
// or not (see Recorder). It returns only when no request is running any more, so the
// recorders can be read safely afterwards.
func Run(ctx context.Context, c RunConfig, streams []*Stream) {
	runCtx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	stop := c.Start.Add(c.Length)
	measureFrom := c.Start.Add(c.Warmup)
	var wg, inFlight sync.WaitGroup
	for _, s := range streams {
		for _, off := range s.Offsets {
			if off >= c.Warmup {
				s.scheduledMeasured++
			}
		}
		slots := make(chan struct{}, c.MaxInFlight)
		d := Dispatcher{Clock: RealClock{}, Slots: slots, MeasureFrom: measureFrom, Launch: func(f func()) {
			inFlight.Add(1)
			go func() { defer inFlight.Done(); f() }()
		}}
		wg.Go(func() {
			s.result = d.Run(c.Start, stop, s.Offsets, func(sent Sent) {
				defer func() { <-slots }()
				measured := !sent.Scheduled.Before(measureFrom)
				if measured {
					s.sentMeasured.Add(1)
				}
				reqCtx, cancel := context.WithTimeout(runCtx, c.RequestTimeout)
				err := s.Send(reqCtx)
				cancel()
				done := time.Now()
				switch {
				case !measured:
					if err == nil {
						s.Recorder.WarmupOK(done)
					}
				case err == nil:
					s.Recorder.Record(sent, done, "")
				case runCtx.Err() != nil:
					s.Recorder.RecordUnfinished(sent, done)
				default:
					s.Recorder.Record(sent, done, status.Code(err).String())
				}
			})
			for _, off := range s.Offsets[len(s.Offsets)-s.result.Unsent:] {
				if off >= c.Warmup {
					s.Recorder.RecordUnsent(c.Start.Add(off), stop)
				}
			}
		})
	}
	wg.Wait()
	done := make(chan struct{})
	go func() { inFlight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(c.Drain):
		cancelAll()
		<-done
	}
}

// Outcome returns the dispatch result and the measured-window counts of a stream.
func (s *Stream) Outcome() (r Result, scheduled, sent int) {
	return s.result, s.scheduledMeasured, int(s.sentMeasured.Load())
}

// UpdateSender sends batches of fleet updates. Building a batch is serialized, because
// the fleet is not safe for concurrent use; sending is not.
func UpdateSender(client pb.LocationServiceClient, fleet *Fleet, batch int) func(context.Context) error {
	var mu sync.Mutex
	return func(ctx context.Context) error {
		mu.Lock()
		now := time.Now()
		vs := fleet.NextUpdates(batch, now)
		mu.Unlock()
		req := &pb.UpdateLocationsRequest{Updates: make([]*pb.LocationUpdate, len(vs))}
		for i, v := range vs {
			req.Updates[i] = &pb.LocationUpdate{
				VehicleId: v.ID, Seq: v.Seq, Lat: proto.Float64(v.Lat), Lng: proto.Float64(v.Lng), SpeedKmh: v.SpeedKmh,
				EventTime: timestamppb.New(now),
			}
		}
		_, err := client.UpdateLocations(ctx, req)
		return err
	}
}

// QuerySender sends nearest-k queries from points drawn by spots.
func QuerySender(client pb.QueryServiceClient, spots *HotSpots, rng *rand.Rand, k uint32) func(context.Context) error {
	var mu sync.Mutex
	return func(ctx context.Context) error {
		mu.Lock()
		lat, lng := spots.Point(rng)
		mu.Unlock()
		_, err := client.FindNearest(ctx, &pb.FindNearestRequest{Lat: proto.Float64(lat), Lng: proto.Float64(lng), K: k})
		return err
	}
}
