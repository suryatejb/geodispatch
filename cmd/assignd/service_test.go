package main

import (
	"context"
	"errors"
	"fmt"
	"net"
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
		{raftnode.ErrCoveredBySnapshot, codes.Unavailable},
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

// v4 and v6 make an address with port 50061 from its bytes. Addresses other than
// loopback are built, not written: the project keeps IP addresses out of its files, and
// its leak scan refuses IPv4 literals other than 127.0.0.1.
func v4(a, b, c, d byte) string { return net.JoinHostPort(net.IPv4(a, b, c, d).String(), "50061") }

// v6 takes the first and the last bytes of an IPv6 address (the rest are zero), and a
// zone, if any.
func v6(first, last []byte, zone string) string {
	ip := make(net.IP, net.IPv6len)
	copy(ip, first)
	copy(ip[net.IPv6len-len(last):], last)
	host := ip.String()
	if zone != "" {
		host += "%" + zone
	}
	return net.JoinHostPort(host, "50061")
}

// mapped writes the IPv4 address a.b.c.d in its IPv4-mapped IPv6 form, in hex
// (net.IP's String would print it as IPv4).
func mapped(a, b, c, d byte) string {
	return "[::ffff:" + fmt.Sprintf("%x:%x", uint16(a)<<8|uint16(b), uint16(c)<<8|uint16(d)) + "]:50061"
}

// Until TLS is built, every address is a loopback IP: -listen's and each of -peers'.
// Anything else, a name included, is refused, naming the address.
func TestOnlyLoopbackAddresses(t *testing.T) {
	ok := map[uint64]string{1: "127.0.0.1:5001", 2: "[::1]:5002", 3: mapped(127, 0, 0, 1), 4: v4(127, 0, 0, 2), 5: v4(127, 255, 255, 254)}
	if err := loopbackOnly("127.0.0.1:50061", ok); err != nil {
		t.Fatalf("loopback addresses refused: %v", err)
	}
	for _, l := range []string{"[::1]:50061", v4(127, 1, 2, 3)} {
		if err := loopbackOnly(l, ok); err != nil {
			t.Fatalf("-listen on %s refused: %v", l, err)
		}
	}
	for _, bad := range []string{
		v4(0, 0, 0, 0), v4(128, 0, 0, 1), v4(126, 255, 255, 255), v4(10, 1, 2, 3), v4(192, 168, 1, 2), v4(169, 254, 1, 2),
		mapped(0, 0, 0, 0), mapped(10, 1, 2, 3),
		v6(nil, nil, ""), v6([]byte{0x20, 0x01, 0x0d, 0xb8}, []byte{1}, ""), v6([]byte{0xfd}, []byte{1}, ""),
		v6([]byte{0xfe, 0x80}, []byte{1}, ""), v6([]byte{0xfe, 0x80}, []byte{1}, "lo"),
		"localhost:50061", "example.test:50061", ":50061"} {
		if err := loopbackOnly(bad, ok); err == nil || !strings.Contains(err.Error(), "-listen") || !strings.Contains(err.Error(), bad) {
			t.Errorf("-listen %q: %v", bad, err)
		}
		peers := map[uint64]string{1: "127.0.0.1:5001", 2: bad, 3: "127.0.0.1:5003"}
		if err := loopbackOnly("127.0.0.1:50061", peers); err == nil || !strings.Contains(err.Error(), "replica 2") || !strings.Contains(err.Error(), bad) {
			t.Errorf("-peers with %q: %v", bad, err)
		}
	}
}

// Each call becomes the command it names, with every field of its request.
func TestRequestsMapToCommands(t *testing.T) {
	var got assign.Command
	s := &service{node: proposeFunc(func(_ context.Context, c assign.Command) (assign.Result, error) {
		got = c
		return assign.Result{Code: assign.OK}, nil
	})}
	ctx := context.Background()
	for _, c := range []struct {
		call func() error
		want assign.Command
	}{
		{func() error {
			_, err := s.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v", Seq: 7, Status: geov1.SelfStatus_SELF_STATUS_OFFLINE})
			return err
		}, assign.Command{Kind: assign.UpdateVehicle, VehicleID: "v", Seq: 7, Status: assign.Offline}},
		{func() error {
			_, err := s.UpdateVehicle(ctx, &geov1.UpdateVehicleRequest{VehicleId: "v", Seq: 8, Status: geov1.SelfStatus_SELF_STATUS_AVAILABLE})
			return err
		}, assign.Command{Kind: assign.UpdateVehicle, VehicleID: "v", Seq: 8, Status: assign.Available}},
		{func() error {
			_, err := s.Assign(ctx, &geov1.AssignRequest{VehicleId: "v", ExpectedVersion: 3, RiderId: "r", IdempotencyKey: "k"})
			return err
		}, assign.Command{Kind: assign.Assign, VehicleID: "v", ExpectedVersion: 3, RiderID: "r", IdempotencyKey: "k"}},
		{func() error {
			_, err := s.Renew(ctx, &geov1.RenewRequest{AssignmentId: "a", FencingToken: 9})
			return err
		}, assign.Command{Kind: assign.Renew, AssignmentID: "a", FencingToken: 9}},
		{func() error {
			_, err := s.Complete(ctx, &geov1.CompleteRequest{AssignmentId: "a", FencingToken: 9, IdempotencyKey: "k2"})
			return err
		}, assign.Command{Kind: assign.Complete, AssignmentID: "a", FencingToken: 9, IdempotencyKey: "k2"}},
	} {
		got = assign.Command{}
		if err := c.call(); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("proposed %+v, want %+v", got, c.want)
		}
	}
}

// A result reaches the client with every field: the code, the reason, the vehicle's
// version, whether it was a retry, and both assignments, each whole.
func TestResultMapsEveryField(t *testing.T) {
	a := &assign.Assignment{ID: "a1", RiderID: "r1", VehicleID: "v1", FencingToken: 4, LeaseExpiry: 1234, State: assign.Completed}
	cur := &assign.Assignment{ID: "a2", RiderID: "r2", VehicleID: "v1", FencingToken: 5, LeaseExpiry: 5678, State: assign.Active}
	s := &service{node: proposeFunc(func(context.Context, assign.Command) (assign.Result, error) {
		return assign.Result{Code: assign.Conflict, Reason: "taken", Vehicle: &assign.Vehicle{ID: "v1", Version: 6},
			Assignment: a, Current: cur, Retried: true}, nil
	})}
	resp, err := s.Assign(context.Background(), &geov1.AssignRequest{})
	if err != nil {
		t.Fatal(err)
	}
	r := resp.GetResult()
	if r.GetCode() != geov1.ResultCode_RESULT_CODE_CONFLICT || r.GetReason() != "taken" || r.GetVehicleVersion() != 6 || !r.GetRetried() {
		t.Errorf("result %v", r)
	}
	for _, c := range []struct {
		got  *geov1.Assignment
		want *assign.Assignment
		st   geov1.AssignmentState
	}{{r.GetAssignment(), a, geov1.AssignmentState_ASSIGNMENT_STATE_COMPLETED}, {r.GetCurrent(), cur, geov1.AssignmentState_ASSIGNMENT_STATE_ACTIVE}} {
		g, w := c.got, c.want
		if g.GetId() != w.ID || g.GetRiderId() != w.RiderID || g.GetVehicleId() != w.VehicleID || g.GetFencingToken() != w.FencingToken ||
			g.GetLeaseExpiryUnixNano() != w.LeaseExpiry || g.GetState() != c.st {
			t.Errorf("assignment %v, want %+v", g, w)
		}
	}
}
