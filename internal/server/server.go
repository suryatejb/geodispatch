// Package server puts the spatial index behind the gRPC API: it checks every update and
// query, and counts what it accepts, drops and rejects.
package server

import (
	"context"
	"errors"
	"math"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/index"
)

// Limits on requests.
const (
	// MaxK is the most vehicles one query may ask for. Dispatch tries the nearest few
	// candidates in turn, so 100 is far more than it needs. The limit keeps one query
	// from holding the index's read lock while it sorts the whole fleet.
	MaxK = 100
	// MaxBatch is the most updates in one request. At the target of 10,000 updates per
	// second, an ingester sending ten batches a second needs 1,000. A full batch is about
	// 100 KB, far below gRPC's default 4 MB message limit.
	MaxBatch = 1000
	// MaxFutureSkew is how far ahead of the server's clock an event time may be. Phone
	// and vehicle clocks drift by seconds, not minutes; anything further ahead is a wrong
	// clock or wrong data, and would look fresh for longer than it is.
	MaxFutureSkew = 5 * time.Minute
	// MaxSpeedKmh is GeoPulse's limit.
	MaxSpeedKmh = 300
)

// Server implements LocationService and QueryService.
type Server struct {
	pb.UnimplementedLocationServiceServer
	pb.UnimplementedQueryServiceServer

	index   *index.Index
	metrics *Metrics
	now     func() time.Time
}

// New returns a server for the index. now is the clock that event times are checked
// against; nil means the system clock.
func New(ix *index.Index, m *Metrics, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	return &Server{index: ix, metrics: m, now: now}
}

// Register adds both services to a gRPC server.
func (s *Server) Register(g *grpc.Server) {
	pb.RegisterLocationServiceServer(g, s)
	pb.RegisterQueryServiceServer(g, s)
}

// UpdateLocations applies each update on its own: a bad one is reported and the others
// still go in. Only a batch that is too large is refused as a whole.
func (s *Server) UpdateLocations(_ context.Context, req *pb.UpdateLocationsRequest) (*pb.UpdateLocationsResponse, error) {
	if len(req.GetUpdates()) > MaxBatch {
		s.metrics.requestRejected("UpdateLocations", "batch_too_large")
		return nil, status.Errorf(codes.InvalidArgument, "a batch may hold at most %d updates, this one has %d", MaxBatch, len(req.GetUpdates()))
	}
	resp := &pb.UpdateLocationsResponse{}
	now := s.now()
	for i, u := range req.GetUpdates() {
		if reason := s.check(u, now); reason != pb.RejectReason_REJECT_REASON_UNSPECIFIED {
			resp.Rejected = append(resp.Rejected, &pb.RejectedUpdate{Index: uint32(i), Reason: reason})
			s.metrics.updateRejected(reason)
			continue
		}
		err := s.index.Apply(index.Update{
			VehicleID: u.GetVehicleId(),
			Seq:       u.GetSeq(),
			Lat:       u.GetLat(),
			Lng:       u.GetLng(),
			Available: available(u.GetStatusHint()),
			EventTime: u.GetEventTime().AsTime(),
		})
		switch {
		case err == nil:
			resp.Applied++
			s.metrics.updateApplied()
		case errors.Is(err, index.ErrDuplicateSeq), errors.Is(err, index.ErrOutOfOrderSeq):
			reason := pb.DropReason_DROP_REASON_OUT_OF_ORDER
			if errors.Is(err, index.ErrDuplicateSeq) {
				reason = pb.DropReason_DROP_REASON_DUPLICATE
			}
			resp.Dropped = append(resp.Dropped, &pb.DroppedUpdate{Index: uint32(i), Reason: reason})
			s.metrics.updateDropped(reason)
		default:
			// check accepts nothing the index refuses, so this is a bug.
			return nil, status.Errorf(codes.Internal, "update %d: %v", i, err)
		}
	}
	return resp, nil
}

// check returns why an update is invalid, or REJECT_REASON_UNSPECIFIED if it is valid.
// It repeats the index's own rules so that each failure gets its own reason.
func (s *Server) check(u *pb.LocationUpdate, now time.Time) pb.RejectReason {
	if n := len([]rune(u.GetVehicleId())); n < 1 || n > index.MaxVehicleIDLength {
		return pb.RejectReason_REJECT_REASON_INVALID_VEHICLE_ID
	}
	if u.GetSeq() < 1 {
		return pb.RejectReason_REJECT_REASON_INVALID_SEQ
	}
	if !validPosition(u.GetLat(), u.GetLng()) {
		return pb.RejectReason_REJECT_REASON_INVALID_POSITION
	}
	if speed := u.GetSpeedKmh(); !(speed >= 0 && speed <= MaxSpeedKmh) {
		return pb.RejectReason_REJECT_REASON_INVALID_SPEED
	}
	if u.GetEventTime() == nil || u.GetEventTime().CheckValid() != nil {
		return pb.RejectReason_REJECT_REASON_INVALID_EVENT_TIME
	}
	if u.GetEventTime().AsTime().After(now.Add(MaxFutureSkew)) {
		return pb.RejectReason_REJECT_REASON_EVENT_TIME_IN_FUTURE
	}
	return pb.RejectReason_REJECT_REASON_UNSPECIFIED
}

// FindNearest returns the nearest available vehicles.
func (s *Server) FindNearest(_ context.Context, req *pb.FindNearestRequest) (*pb.FindNearestResponse, error) {
	if !validPosition(req.GetLat(), req.GetLng()) {
		s.metrics.requestRejected("FindNearest", "invalid_position")
		return nil, status.Error(codes.InvalidArgument, "latitude must be -90 to 90 and longitude -180 to 180")
	}
	if k := req.GetK(); k < 1 || k > MaxK {
		s.metrics.requestRejected("FindNearest", "k_out_of_range")
		return nil, status.Errorf(codes.InvalidArgument, "k must be 1 to %d", MaxK)
	}
	found, err := s.index.Nearest(req.GetLat(), req.GetLng(), int(req.GetK()))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "search: %v", err)
	}
	resp := &pb.FindNearestResponse{Vehicles: make([]*pb.NearbyVehicle, len(found))}
	for i, n := range found {
		resp.Vehicles[i] = &pb.NearbyVehicle{
			VehicleId:      n.VehicleID,
			Lat:            n.Lat,
			Lng:            n.Lng,
			DistanceMeters: n.DistanceMeters,
			Seq:            n.Seq,
			UpdatedAt:      timestamp(n.UpdatedAt),
		}
	}
	return resp, nil
}

// available treats a missing status as available, because GeoPulse pings carry none.
func available(st pb.VehicleStatus) bool {
	return st == pb.VehicleStatus_VEHICLE_STATUS_UNSPECIFIED || st == pb.VehicleStatus_VEHICLE_STATUS_AVAILABLE
}

// validPosition is also false for NaN and infinity.
func validPosition(lat, lng float64) bool {
	return math.Abs(lat) <= 90 && math.Abs(lng) <= 180
}
