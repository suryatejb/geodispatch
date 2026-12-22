package server

import (
	"context"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/index"
)

// clock is the server's time in these tests, so the future check doesn't depend on when
// the test runs.
var clock = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type fixture struct {
	conn     *grpc.ClientConn
	location pb.LocationServiceClient
	query    pb.QueryServiceClient
	reg      *prometheus.Registry
	index    *index.Index
}

// start runs the server in memory: gRPC over bufconn, no network port.
func start(t *testing.T) fixture {
	t.Helper()
	ix, err := index.New(9)
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg, ix.Len)
	g := grpc.NewServer(grpc.StatsHandler(m.StatsHandler()))
	New(ix, m, func() time.Time { return clock }).Register(g)
	lis := bufconn.Listen(1 << 20)
	go func() { _ = g.Serve(lis) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fixture{conn, pb.NewLocationServiceClient(conn), pb.NewQueryServiceClient(conn), reg, ix}
}

// counters returns every counter sample, keyed by name and labels.
func (f fixture) counters(t *testing.T) map[string]float64 {
	t.Helper()
	families, err := f.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, fam := range families {
		if !strings.HasSuffix(fam.GetName(), "_total") {
			continue
		}
		for _, metric := range fam.GetMetric() {
			key := fam.GetName()
			for _, l := range metric.GetLabel() {
				key += " " + l.GetName() + "=" + l.GetValue()
			}
			out[key] = metric.GetCounter().GetValue()
		}
	}
	return out
}

// callCount returns how many calls of a method the duration histogram holds with this code.
func (f fixture) callCount(t *testing.T, method, code string) uint64 {
	t.Helper()
	families, err := f.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range families {
		if fam.GetName() != "geodispatch_rpc_duration_seconds" {
			continue
		}
		for _, m := range fam.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["method"] == method && labels["code"] == code {
				return m.GetHistogram().GetSampleCount()
			}
		}
	}
	return 0
}

// timedCalls waits for want calls of a method with this code to be timed, and returns how
// many were. gRPC times a call in the stats handler after the response is sent, so the
// client can see the response first; a test that reads the count at once can miss the call.
// It waits up to 5 s, and returns the count it reached, which the caller compares with want.
func (f fixture) timedCalls(t *testing.T, method, code string, want uint64) uint64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	n := f.callCount(t, method, code)
	for n < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		n = f.callCount(t, method, code)
	}
	return n
}

// expectOnly fails unless exactly the named counter went up, by exactly one.
func expectOnly(t *testing.T, before, after map[string]float64, key string) {
	t.Helper()
	if _, ok := after[key]; !ok {
		t.Fatalf("no counter %q", key)
	}
	for k, v := range after {
		want := before[k]
		if k == key {
			want++
		}
		if v != want {
			t.Errorf("counter %q is %v, want %v", k, v, want)
		}
	}
}

func valid() *pb.LocationUpdate {
	return &pb.LocationUpdate{
		VehicleId: "vehicle-00001",
		Seq:       1,
		Lat:       proto.Float64(40.75),
		Lng:       proto.Float64(-73.96),
		SpeedKmh:  30,
		EventTime: timestamppb.New(clock),
	}
}

func TestEachBadUpdateHasItsOwnReason(t *testing.T) {
	tests := []struct {
		name   string
		change func(*pb.LocationUpdate)
		want   pb.RejectReason
		metric string
	}{
		{"missing vehicle_id", func(u *pb.LocationUpdate) { u.VehicleId = "" }, pb.RejectReason_REJECT_REASON_INVALID_VEHICLE_ID, "invalid_vehicle_id"},
		{"vehicle_id too long", func(u *pb.LocationUpdate) { u.VehicleId = strings.Repeat("v", 101) }, pb.RejectReason_REJECT_REASON_INVALID_VEHICLE_ID, "invalid_vehicle_id"},
		{"missing seq, as GeoPulse allows", func(u *pb.LocationUpdate) { u.Seq = 0 }, pb.RejectReason_REJECT_REASON_INVALID_SEQ, "invalid_seq"},
		{"negative seq", func(u *pb.LocationUpdate) { u.Seq = -1 }, pb.RejectReason_REJECT_REASON_INVALID_SEQ, "invalid_seq"},
		{"latitude missing", func(u *pb.LocationUpdate) { u.Lat = nil }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"longitude missing", func(u *pb.LocationUpdate) { u.Lng = nil }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"status_hint not in the enum", func(u *pb.LocationUpdate) { u.StatusHint = pb.VehicleStatus(7) }, pb.RejectReason_REJECT_REASON_INVALID_STATUS, "invalid_status"},
		{"event_time in 1970, a default", func(u *pb.LocationUpdate) { u.EventTime = &timestamppb.Timestamp{} }, pb.RejectReason_REJECT_REASON_INVALID_EVENT_TIME, "invalid_event_time"},
		{"event_time just before 2000", func(u *pb.LocationUpdate) { u.EventTime = timestamppb.New(MinEventTime.Add(-time.Nanosecond)) }, pb.RejectReason_REJECT_REASON_INVALID_EVENT_TIME, "invalid_event_time"},
		{"latitude out of range", func(u *pb.LocationUpdate) { u.Lat = proto.Float64(90.5) }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"longitude out of range", func(u *pb.LocationUpdate) { u.Lng = proto.Float64(-180.5) }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"latitude NaN", func(u *pb.LocationUpdate) { u.Lat = proto.Float64(math.NaN()) }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"longitude infinite", func(u *pb.LocationUpdate) { u.Lng = proto.Float64(math.Inf(1)) }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"negative speed", func(u *pb.LocationUpdate) { u.SpeedKmh = -1 }, pb.RejectReason_REJECT_REASON_INVALID_SPEED, "invalid_speed"},
		{"speed NaN", func(u *pb.LocationUpdate) { u.SpeedKmh = math.NaN() }, pb.RejectReason_REJECT_REASON_INVALID_SPEED, "invalid_speed"},
		{"speed too high", func(u *pb.LocationUpdate) { u.SpeedKmh = 300.1 }, pb.RejectReason_REJECT_REASON_INVALID_SPEED, "invalid_speed"},
		{"missing event_time", func(u *pb.LocationUpdate) { u.EventTime = nil }, pb.RejectReason_REJECT_REASON_INVALID_EVENT_TIME, "invalid_event_time"},
		{"invalid event_time", func(u *pb.LocationUpdate) { u.EventTime = &timestamppb.Timestamp{Nanos: -1} }, pb.RejectReason_REJECT_REASON_INVALID_EVENT_TIME, "invalid_event_time"},
		{"event_time too far ahead", func(u *pb.LocationUpdate) {
			u.EventTime = timestamppb.New(clock.Add(MaxFutureSkew + time.Second))
		}, pb.RejectReason_REJECT_REASON_EVENT_TIME_IN_FUTURE, "event_time_in_future"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := start(t)
			u := valid()
			tt.change(u)
			before := f.counters(t)
			resp, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{u}})
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.GetRejected()) != 1 || resp.GetRejected()[0].GetReason() != tt.want || resp.GetApplied() != 0 {
				t.Fatalf("got %v, want one rejection for %v", resp, tt.want)
			}
			expectOnly(t, before, f.counters(t), "geodispatch_updates_rejected_total reason="+tt.metric)
			if f.index.Len() != 0 {
				t.Error("the rejected update reached the index")
			}
		})
	}
}

// The limits themselves are accepted, so each check is no stricter than it says.
func TestLimitsThemselvesAreAccepted(t *testing.T) {
	f := start(t)
	edge := []*pb.LocationUpdate{valid(), valid(), valid()}
	edge[0].VehicleId, edge[0].Lat, edge[0].Lng, edge[0].SpeedKmh = strings.Repeat("v", 100), proto.Float64(90), proto.Float64(180), 0
	edge[1].VehicleId, edge[1].Lat, edge[1].Lng, edge[1].SpeedKmh = "b", proto.Float64(-90), proto.Float64(-180), MaxSpeedKmh
	edge[2].VehicleId, edge[2].EventTime = "c", timestamppb.New(clock.Add(MaxFutureSkew))
	resp, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: edge})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetApplied() != 3 {
		t.Errorf("got %v, want all three applied", resp)
	}
}

func TestOneBadUpdateDoesNotRejectTheBatch(t *testing.T) {
	f := start(t)
	bad := valid()
	bad.VehicleId = ""
	second := valid()
	second.VehicleId = "vehicle-00002"
	resp, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{valid(), bad, second}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetApplied() != 2 || len(resp.GetRejected()) != 1 || resp.GetRejected()[0].GetIndex() != 1 {
		t.Errorf("got %v, want 2 applied and update 1 rejected", resp)
	}
	if f.index.Len() != 2 {
		t.Errorf("index holds %d vehicles, want 2", f.index.Len())
	}
}

func TestDuplicateAndOutOfOrderUpdatesAreDropped(t *testing.T) {
	f := start(t)
	at := func(seq int64, lat float64) *pb.LocationUpdate {
		u := valid()
		u.Seq, u.Lat = seq, proto.Float64(lat)
		return u
	}
	if _, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{at(5, 40.75)}}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		update *pb.LocationUpdate
		want   pb.DropReason
		metric string
	}{
		{"duplicate", at(5, 40.70), pb.DropReason_DROP_REASON_DUPLICATE, "duplicate"},
		{"out of order", at(4, 40.70), pb.DropReason_DROP_REASON_OUT_OF_ORDER, "out_of_order"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := f.counters(t)
			resp, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{tt.update}})
			if err != nil {
				t.Fatalf("a dropped update must not be an error: %v", err)
			}
			if len(resp.GetDropped()) != 1 || resp.GetDropped()[0].GetReason() != tt.want || len(resp.GetRejected()) != 0 || resp.GetApplied() != 0 {
				t.Fatalf("got %v, want one drop for %v", resp, tt.want)
			}
			expectOnly(t, before, f.counters(t), "geodispatch_updates_dropped_total reason="+tt.metric)
			got, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: 1})
			if err != nil {
				t.Fatal(err)
			}
			if v := got.GetVehicles(); len(v) != 1 || v[0].GetSeq() != 5 || v[0].GetLat() != 40.75 {
				t.Errorf("index changed: %v", v)
			}
		})
	}
}

func TestBadRequestsAreRefusedAndCounted(t *testing.T) {
	tooMany := make([]*pb.LocationUpdate, MaxBatch+1)
	for i := range tooMany {
		tooMany[i] = valid()
	}
	tests := []struct {
		name   string
		call   func(fixture) error
		metric string
	}{
		{"batch too large", func(f fixture) error {
			_, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: tooMany})
			return err
		}, "method=/geodispatch.v1.LocationService/UpdateLocations reason=batch_too_large"},
		{"k zero", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: 0})
			return err
		}, "method=/geodispatch.v1.QueryService/FindNearest reason=k_out_of_range"},
		{"k too large", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: MaxK + 1})
			return err
		}, "method=/geodispatch.v1.QueryService/FindNearest reason=k_out_of_range"},
		{"query position NaN", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(math.NaN()), Lng: proto.Float64(-73.96), K: 1})
			return err
		}, "method=/geodispatch.v1.QueryService/FindNearest reason=invalid_position"},
		{"query latitude missing", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lng: proto.Float64(-73.96), K: 1})
			return err
		}, "method=/geodispatch.v1.QueryService/FindNearest reason=invalid_position"},
		{"query longitude missing", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(40.75), K: 1})
			return err
		}, "method=/geodispatch.v1.QueryService/FindNearest reason=invalid_position"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := start(t)
			before := f.counters(t)
			if err := tt.call(f); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("got %v, want InvalidArgument", err)
			}
			expectOnly(t, before, f.counters(t), "geodispatch_requests_rejected_total "+tt.metric)
			// The call is timed with the status code it got.
			method := strings.Fields(tt.metric)[0][len("method="):]
			if n := f.timedCalls(t, method, "InvalidArgument", 1); n != 1 {
				t.Errorf("%d calls of %s timed with code InvalidArgument, want 1", n, method)
			}
			if f.index.Len() != 0 {
				t.Error("a refused request reached the index")
			}
		})
	}
	t.Run("the largest batch and k are allowed", func(t *testing.T) {
		f := start(t)
		full := make([]*pb.LocationUpdate, MaxBatch)
		for i := range full {
			full[i] = valid()
			full[i].Seq = int64(i + 1)
		}
		// All are for one vehicle, in rising order, so each applies over the last.
		resp, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: full})
		if err != nil || resp.GetApplied() != MaxBatch {
			t.Fatalf("got %v, %v; want %d applied", resp, err, MaxBatch)
		}
		if _, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: MaxK}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFindNearestReturnsWhatWasStored(t *testing.T) {
	f := start(t)
	near, far, busy := valid(), valid(), valid()
	far.VehicleId, far.Lat = "far", proto.Float64(40.80)
	busy.VehicleId, busy.StatusHint = "busy", pb.VehicleStatus_VEHICLE_STATUS_ASSIGNED
	if _, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{far, busy, near}}); err != nil {
		t.Fatal(err)
	}
	got, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: proto.Float64(40.75), Lng: proto.Float64(-73.96), K: 5})
	if err != nil {
		t.Fatal(err)
	}
	v := got.GetVehicles()
	if len(v) != 2 || v[0].GetVehicleId() != "vehicle-00001" || v[1].GetVehicleId() != "far" {
		t.Fatalf("got %v, want vehicle-00001 then far, and not the assigned one", v)
	}
	if !v[0].GetEventTime().AsTime().Equal(clock) || v[0].GetDistanceMeters() != 0 {
		t.Errorf("got %v, want the stored event time and distance 0", v[0])
	}
}

// rawCodec sends bytes as they are, to build requests that a real client couldn't.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error)   { return v.([]byte), nil }
func (rawCodec) Unmarshal(b []byte, v any) error { *(v.(*[]byte)) = b; return nil }
func (rawCodec) Name() string                    { return "proto" }

// A request that gRPC can't decode never reaches the handler, but it is still a malformed
// update, so it must be counted: the call is timed with the code gRPC gives it.
func TestUndecodableRequestIsCounted(t *testing.T) {
	f := start(t)
	// UpdateLocationsRequest{updates: [{vehicle_id: "\xff"}]}: invalid UTF-8 in a string.
	request := []byte{0x0a, 0x03, 0x0a, 0x01, 0xff}
	var reply []byte
	err := f.conn.Invoke(t.Context(), pb.LocationService_UpdateLocations_FullMethodName, request, &reply, grpc.ForceCodec(rawCodec{}))
	code := status.Code(err)
	if code == codes.OK {
		t.Fatal("the server accepted invalid UTF-8")
	}
	if n := f.timedCalls(t, pb.LocationService_UpdateLocations_FullMethodName, code.String(), 1); n != 1 {
		t.Errorf("%d undecodable calls timed with code %v, want 1", n, code)
	}
	if f.index.Len() != 0 {
		t.Error("an undecodable request reached the index")
	}
}

// Made-up method names come from the client, so they must not become label values.
func TestUnknownMethodAddsNoSeries(t *testing.T) {
	f := start(t)
	var reply []byte
	err := f.conn.Invoke(t.Context(), "/made.up.Service/Method", []byte{}, &reply, grpc.ForceCodec(rawCodec{}))
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("got %v, want Unimplemented", err)
	}
	if n := f.callCount(t, "/made.up.Service/Method", "Unimplemented"); n != 0 {
		t.Errorf("the made-up method has its own series, with %d calls", n)
	}
}

// check repeats the index's rules: anything it accepts, the index must accept too, or the
// server would have to fail the whole batch.
func FuzzCheckAgreesWithIndex(f *testing.F) {
	f.Add("v", int64(1), 40.75, -73.96, true, 30.0, int32(1), int64(1_766_000_000))
	f.Add("", int64(0), math.NaN(), 0.0, false, -1.0, int32(9), int64(0))
	f.Add("\xff", int64(-1), 91.0, 181.0, true, 301.0, int32(-1), int64(-62_135_596_800))
	f.Fuzz(func(t *testing.T, id string, seq int64, lat, lng float64, hasPosition bool, speed float64, st int32, seconds int64) {
		u := &pb.LocationUpdate{VehicleId: id, Seq: seq, SpeedKmh: speed, StatusHint: pb.VehicleStatus(st),
			EventTime: &timestamppb.Timestamp{Seconds: seconds}}
		if hasPosition {
			u.Lat, u.Lng = proto.Float64(lat), proto.Float64(lng)
		}
		s := New(nil, nil, func() time.Time { return clock })
		if s.check(u, clock) != pb.RejectReason_REJECT_REASON_UNSPECIFIED {
			return
		}
		ix, err := index.New(9)
		if err != nil {
			t.Fatal(err)
		}
		if err := ix.Apply(index.Update{VehicleID: id, Seq: seq, Lat: u.GetLat(), Lng: u.GetLng(), EventTime: u.GetEventTime().AsTime()}); err != nil {
			t.Fatalf("check accepted %v, but the index refuses it: %v", u, err)
		}
	})
}

// A valid update counts once as applied, and nothing else moves.
func TestValidUpdateCountsOnce(t *testing.T) {
	f := start(t)
	before := f.counters(t)
	resp, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{valid()}})
	if err != nil || resp.GetApplied() != 1 {
		t.Fatalf("got %v, %v; want 1 applied", resp, err)
	}
	expectOnly(t, before, f.counters(t), "geodispatch_updates_applied_total")
}
