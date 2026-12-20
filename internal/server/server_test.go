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
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/suryatejb/geodispatch/api/geodispatch/v1"
	"github.com/suryatejb/geodispatch/internal/index"
)

// clock is the server's time in these tests, so the future check doesn't depend on when
// the test runs.
var clock = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type fixture struct {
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
	g := grpc.NewServer(grpc.UnaryInterceptor(m.Interceptor))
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
	return fixture{pb.NewLocationServiceClient(conn), pb.NewQueryServiceClient(conn), reg, ix}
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
		Lat:       40.75,
		Lng:       -73.96,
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
		{"latitude out of range", func(u *pb.LocationUpdate) { u.Lat = 90.5 }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"longitude out of range", func(u *pb.LocationUpdate) { u.Lng = -180.5 }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"latitude NaN", func(u *pb.LocationUpdate) { u.Lat = math.NaN() }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
		{"longitude infinite", func(u *pb.LocationUpdate) { u.Lng = math.Inf(1) }, pb.RejectReason_REJECT_REASON_INVALID_POSITION, "invalid_position"},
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
	edge[0].VehicleId, edge[0].Lat, edge[0].Lng, edge[0].SpeedKmh = strings.Repeat("v", 100), 90, 180, 0
	edge[1].VehicleId, edge[1].Lat, edge[1].Lng, edge[1].SpeedKmh = "b", -90, -180, MaxSpeedKmh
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
		u.Seq, u.Lat = seq, lat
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
			got, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: 40.75, Lng: -73.96, K: 1})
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
		}, "method=UpdateLocations reason=batch_too_large"},
		{"k zero", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: 40.75, Lng: -73.96, K: 0})
			return err
		}, "method=FindNearest reason=k_out_of_range"},
		{"k too large", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: 40.75, Lng: -73.96, K: MaxK + 1})
			return err
		}, "method=FindNearest reason=k_out_of_range"},
		{"query position NaN", func(f fixture) error {
			_, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: math.NaN(), Lng: -73.96, K: 1})
			return err
		}, "method=FindNearest reason=invalid_position"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := start(t)
			before := f.counters(t)
			if err := tt.call(f); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("got %v, want InvalidArgument", err)
			}
			expectOnly(t, before, f.counters(t), "geodispatch_requests_rejected_total "+tt.metric)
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
		if _, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: 40.75, Lng: -73.96, K: MaxK}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFindNearestReturnsWhatWasStored(t *testing.T) {
	f := start(t)
	near, far, busy := valid(), valid(), valid()
	far.VehicleId, far.Lat = "far", 40.80
	busy.VehicleId, busy.StatusHint = "busy", pb.VehicleStatus_VEHICLE_STATUS_ASSIGNED
	if _, err := f.location.UpdateLocations(t.Context(), &pb.UpdateLocationsRequest{Updates: []*pb.LocationUpdate{far, busy, near}}); err != nil {
		t.Fatal(err)
	}
	got, err := f.query.FindNearest(t.Context(), &pb.FindNearestRequest{Lat: 40.75, Lng: -73.96, K: 5})
	if err != nil {
		t.Fatal(err)
	}
	v := got.GetVehicles()
	if len(v) != 2 || v[0].GetVehicleId() != "vehicle-00001" || v[1].GetVehicleId() != "far" {
		t.Fatalf("got %v, want vehicle-00001 then far, and not the assigned one", v)
	}
	if !v[0].GetUpdatedAt().AsTime().Equal(clock) || v[0].GetDistanceMeters() != 0 {
		t.Errorf("got %v, want the stored event time and distance 0", v[0])
	}
}
