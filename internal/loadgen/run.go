package loadgen

import (
	"context"
	"math/rand/v2"
	"sync"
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
	sentMeasured      int
}

// Run drives the streams side by side from start until start+length, records only
// requests scheduled at or after start+warmup, and then waits up to drain for replies.
// Requests still unanswered after that are counted as "unfinished".
func Run(ctx context.Context, start time.Time, length, warmup, drain time.Duration, maxInFlight int, streams []*Stream) {
	stop := start.Add(length)
	var wg, inFlight sync.WaitGroup
	for _, s := range streams {
		for _, off := range s.Offsets {
			if off >= warmup {
				s.scheduledMeasured++
			}
		}
		slots := make(chan struct{}, maxInFlight)
		var mu sync.Mutex
		d := Dispatcher{Clock: RealClock{}, Slots: slots, Launch: func(f func()) {
			inFlight.Add(1)
			go func() { defer inFlight.Done(); f() }()
		}}
		wg.Go(func() {
			s.result = d.Run(start, stop, s.Offsets, func(sent Sent) {
				defer func() { <-slots }()
				measured := sent.Scheduled.Sub(start) >= warmup
				if measured {
					mu.Lock()
					s.sentMeasured++
					mu.Unlock()
				}
				reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				err := s.Send(reqCtx)
				if !measured {
					return
				}
				code := ""
				if err != nil {
					code = status.Code(err).String()
				}
				s.Recorder.Record(sent, time.Now(), code)
			})
		})
	}
	wg.Wait()
	done := make(chan struct{})
	go func() { inFlight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(drain):
		for _, s := range streams {
			s.Recorder.mu.Lock()
			s.Recorder.Errors["unfinished"]++ // at least one; the exact number is unknown here
			s.Recorder.mu.Unlock()
		}
	}
}

// Outcome returns the dispatch result and the measured-window counts of a stream.
func (s *Stream) Outcome() (r Result, scheduled, sent int) {
	return s.result, s.scheduledMeasured, s.sentMeasured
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
