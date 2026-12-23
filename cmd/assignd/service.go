package main

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode"
)

// service is AssignmentService on one replica: each call is a command proposed to the
// group, answered with the result of applying it here.
type service struct {
	geov1.UnimplementedAssignmentServiceServer
	node proposer
}

// proposer is the part of raftnode.Node the service uses.
type proposer interface {
	Propose(ctx context.Context, c assign.Command) (assign.Result, error)
}

func (s *service) UpdateVehicle(ctx context.Context, r *geov1.UpdateVehicleRequest) (*geov1.UpdateVehicleResponse, error) {
	st := assign.VehicleStatus(0)
	switch r.GetStatus() {
	case geov1.SelfStatus_SELF_STATUS_AVAILABLE:
		st = assign.Available
	case geov1.SelfStatus_SELF_STATUS_OFFLINE:
		st = assign.Offline
	}
	res, err := s.propose(ctx, assign.Command{Kind: assign.UpdateVehicle, VehicleID: r.GetVehicleId(), Seq: r.GetSeq(), Status: st})
	if err != nil {
		return nil, err
	}
	return &geov1.UpdateVehicleResponse{Result: res}, nil
}

func (s *service) Assign(ctx context.Context, r *geov1.AssignRequest) (*geov1.AssignResponse, error) {
	res, err := s.propose(ctx, assign.Command{Kind: assign.Assign, VehicleID: r.GetVehicleId(), ExpectedVersion: r.GetExpectedVersion(),
		RiderID: r.GetRiderId(), IdempotencyKey: r.GetIdempotencyKey()})
	if err != nil {
		return nil, err
	}
	return &geov1.AssignResponse{Result: res}, nil
}

func (s *service) Renew(ctx context.Context, r *geov1.RenewRequest) (*geov1.RenewResponse, error) {
	res, err := s.propose(ctx, assign.Command{Kind: assign.Renew, AssignmentID: r.GetAssignmentId(), FencingToken: r.GetFencingToken()})
	if err != nil {
		return nil, err
	}
	return &geov1.RenewResponse{Result: res}, nil
}

func (s *service) Complete(ctx context.Context, r *geov1.CompleteRequest) (*geov1.CompleteResponse, error) {
	res, err := s.propose(ctx, assign.Command{Kind: assign.Complete, AssignmentID: r.GetAssignmentId(), FencingToken: r.GetFencingToken(),
		IdempotencyKey: r.GetIdempotencyKey()})
	if err != nil {
		return nil, err
	}
	return &geov1.CompleteResponse{Result: res}, nil
}

// propose maps the replica's errors to gRPC codes. UNAVAILABLE, DEADLINE_EXCEEDED and
// CANCELED say the outcome is unknown, or that nothing was proposed: the caller retries
// the same request. An error no retry would mend is INTERNAL.
func (s *service) propose(ctx context.Context, c assign.Command) (*geov1.AssignmentResult, error) {
	res, err := s.node.Propose(ctx, c)
	switch {
	case err == nil:
		return toProto(res), nil
	case errors.Is(err, context.DeadlineExceeded):
		return nil, status.Error(codes.DeadlineExceeded, err.Error())
	case errors.Is(err, context.Canceled):
		return nil, status.Error(codes.Canceled, err.Error())
	case errors.Is(err, raftnode.ErrTooBig):
		return nil, status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, raftnode.ErrDropped), errors.Is(err, raftnode.ErrOutcomeUnknown), errors.Is(err, raftnode.ErrCoveredBySnapshot),
		errors.Is(err, raftnode.ErrStopped):
		return nil, status.Error(codes.Unavailable, err.Error())
	default: // not something a retry would mend
		return nil, status.Error(codes.Internal, err.Error())
	}
}

var codeOf = map[assign.Code]geov1.ResultCode{
	assign.OK:         geov1.ResultCode_RESULT_CODE_OK,
	assign.Invalid:    geov1.ResultCode_RESULT_CODE_INVALID,
	assign.NotFound:   geov1.ResultCode_RESULT_CODE_NOT_FOUND,
	assign.Conflict:   geov1.ResultCode_RESULT_CODE_CONFLICT,
	assign.StaleSeq:   geov1.ResultCode_RESULT_CODE_STALE_SEQ,
	assign.StaleToken: geov1.ResultCode_RESULT_CODE_STALE_TOKEN,
	assign.NotActive:  geov1.ResultCode_RESULT_CODE_NOT_ACTIVE,
}

var stateOf = map[assign.AssignmentState]geov1.AssignmentState{
	assign.Active:    geov1.AssignmentState_ASSIGNMENT_STATE_ACTIVE,
	assign.Completed: geov1.AssignmentState_ASSIGNMENT_STATE_COMPLETED,
	assign.Expired:   geov1.AssignmentState_ASSIGNMENT_STATE_EXPIRED,
}

func toProto(r assign.Result) *geov1.AssignmentResult {
	out := &geov1.AssignmentResult{Code: codeOf[r.Code], Reason: r.Reason, Retried: r.Retried,
		Assignment: assignmentProto(r.Assignment), Current: assignmentProto(r.Current)}
	if r.Vehicle != nil {
		out.VehicleVersion = r.Vehicle.Version
	}
	return out
}

func assignmentProto(a *assign.Assignment) *geov1.Assignment {
	if a == nil {
		return nil
	}
	return &geov1.Assignment{Id: a.ID, RiderId: a.RiderID, VehicleId: a.VehicleID, FencingToken: a.FencingToken,
		LeaseExpiryUnixNano: a.LeaseExpiry, State: stateOf[a.State]}
}
