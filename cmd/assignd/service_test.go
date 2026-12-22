package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	geov1 "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/assign"
	"github.com/suryatejb/geodispatch/internal/raftnode"
	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// Every result code and assignment state of the state machine has its own value in the
// API: none falls through to UNSPECIFIED, and no two share one.
func TestEveryCodeAndStateIsMapped(t *testing.T) {
	seen := map[geov1.ResultCode]bool{}
	for c := assign.OK; c <= assign.NotActive; c++ {
		got, ok := codeOf[c]
		if !ok || got == geov1.ResultCode_RESULT_CODE_UNSPECIFIED || seen[got] {
			t.Errorf("code %v maps to %v", c, got)
		}
		seen[got] = true
	}
	if next := assign.NotActive + 1; !strings.HasPrefix(next.String(), "code(") {
		t.Errorf("the state machine has a code after NotActive (%v): map it", next)
	}
	states := map[geov1.AssignmentState]bool{}
	for st := assign.Active; st <= assign.Expired; st++ {
		got, ok := stateOf[st]
		if !ok || got == geov1.AssignmentState_ASSIGNMENT_STATE_UNSPECIFIED || states[got] {
			t.Errorf("state %v maps to %v", st, got)
		}
		states[got] = true
	}
	if next := assign.Expired + 1; !strings.HasPrefix(next.String(), "state(") {
		t.Errorf("the state machine has a state after Expired (%v): map it", next)
	}
}

// A vehicle status the API does not name as available or offline (UNSPECIFIED, or a
// value from a newer client) reaches the state machine as no status, which refuses
// the update as INVALID.
func TestUnnamedStatusIsRefused(t *testing.T) {
	for _, st := range []geov1.SelfStatus{geov1.SelfStatus_SELF_STATUS_UNSPECIFIED, geov1.SelfStatus(99)} {
		m, err := assign.New(assign.DefaultConfig)
		if err != nil {
			t.Fatal(err)
		}
		s := &service{node: proposeFunc(func(_ context.Context, c assign.Command) (assign.Result, error) {
			c.At = 1
			return m.Apply(1, c)
		})}
		resp, err := s.UpdateVehicle(context.Background(), &geov1.UpdateVehicleRequest{VehicleId: "v", Seq: 1, Status: st})
		if err != nil || resp.GetResult().GetCode() != geov1.ResultCode_RESULT_CODE_INVALID {
			t.Errorf("status %v: %v, %v; want INVALID", st, resp, err)
		}
		if _, ok := m.Vehicle("v"); ok {
			t.Errorf("status %v: the vehicle was recorded", st)
		}
	}
}

type proposeFunc func(context.Context, assign.Command) (assign.Result, error)

func (f proposeFunc) Propose(ctx context.Context, c assign.Command) (assign.Result, error) {
	return f(ctx, c)
}

// The replica's errors reach the caller as gRPC codes: the ones whose outcome is
// unknown, or where nothing was proposed, as codes that say to retry; the rest not.
func TestErrorsMapToCodes(t *testing.T) {
	for _, c := range []struct {
		err  error
		want codes.Code
	}{
		{raftnode.ErrDropped, codes.Unavailable},
		{raftnode.ErrOutcomeUnknown, codes.Unavailable},
		{fmt.Errorf("%w: %w", raftnode.ErrStopped, wal.ErrUnsafe), codes.Unavailable},
		{context.DeadlineExceeded, codes.DeadlineExceeded},
		{context.Canceled, codes.Canceled},
		{raftnode.ErrTooBig, codes.InvalidArgument},
		{errors.New("something else"), codes.Internal},
	} {
		s := &service{node: proposeFunc(func(context.Context, assign.Command) (assign.Result, error) { return assign.Result{}, c.err })}
		_, err := s.Assign(context.Background(), &geov1.AssignRequest{})
		if got := status.Code(err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}

// -peers is id=host:port, comma-separated, each ID once and not 0.
func TestParsePeers(t *testing.T) {
	if got, err := parsePeers("1=127.0.0.1:5001, 2=localhost:5002"); err != nil || len(got) != 2 || got[2] != "localhost:5002" {
		t.Fatalf("%v, %v", got, err)
	}
	for _, bad := range []string{"", "1=127.0.0.1", "1=127.0.0.1:5001,2=", "0=127.0.0.1:5001", "x=127.0.0.1:5001",
		"1=127.0.0.1:5001,1=127.0.0.1:5002", "1:127.0.0.1:5001", "1=:5001", "1=h:abc", "1=h:0", "1=h :5001", "1=h:70000"} {
		if got, err := parsePeers(bad); err == nil {
			t.Errorf("%q was accepted: %v", bad, got)
		}
	}
}
