package index

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestNewRejectsOtherResolutions(t *testing.T) {
	for _, resolution := range []int{-1, 0, 7, 11, 15} {
		if _, err := New(resolution); err == nil {
			t.Errorf("New(%d) succeeded", resolution)
		}
	}
}

func TestApplyRejectsInvalidUpdates(t *testing.T) {
	valid := Update{VehicleID: "v", Seq: 1, Lat: 40.75, Lng: -73.96, Available: true}
	tests := []struct {
		name   string
		change func(*Update)
		want   error
	}{
		{"empty ID", func(u *Update) { u.VehicleID = "" }, ErrInvalidVehicleID},
		{"long ID", func(u *Update) { u.VehicleID = strings.Repeat("v", 101) }, ErrInvalidVehicleID},
		{"seq zero", func(u *Update) { u.Seq = 0 }, ErrInvalidSeq},
		{"negative seq", func(u *Update) { u.Seq = -5 }, ErrInvalidSeq},
		{"latitude too high", func(u *Update) { u.Lat = 90.001 }, ErrInvalidPosition},
		{"longitude too low", func(u *Update) { u.Lng = -180.001 }, ErrInvalidPosition},
		{"latitude not a number", func(u *Update) { u.Lat = math.NaN() }, ErrInvalidPosition},
		{"longitude not a number", func(u *Update) { u.Lng = math.NaN() }, ErrInvalidPosition},
		{"infinite latitude", func(u *Update) { u.Lat = math.Inf(-1) }, ErrInvalidPosition},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ix, u := newIndex(t, 9), valid
			tt.change(&u)
			if err := ix.Apply(u); !errors.Is(err, tt.want) {
				t.Errorf("got error %v, want %v", err, tt.want)
			}
			if ix.Len() != 0 {
				t.Error("the rejected update was stored")
			}
		})
	}
	t.Run("limits themselves are allowed", func(t *testing.T) {
		ix := newIndex(t, 9)
		// 100 characters, but 200 bytes.
		mustApply(t, ix, Update{VehicleID: strings.Repeat("é", 100), Seq: math.MaxInt64, Lat: 90, Lng: -180, Available: true})
		mustApply(t, ix, Update{VehicleID: "v", Seq: 1, Lat: -90, Lng: 180, Available: true})
		checkInvariants(t, ix)
	})
}

func TestApplyKeepsTheNewestSeq(t *testing.T) {
	ix := newIndex(t, 9)
	t5 := time.Date(2026, 12, 20, 10, 0, 5, 0, time.UTC)
	mustApply(t, ix, Update{VehicleID: "v", Seq: 5, Lat: 40.75, Lng: -73.96, Available: true, EventTime: t5})
	stale := []Update{
		{VehicleID: "v", Seq: 5, Lat: 40.75, Lng: -73.96, Available: true, EventTime: t5}, // exact duplicate
		{VehicleID: "v", Seq: 5, Lat: 41, Lng: -73, Available: false},                     // same seq, other content
		{VehicleID: "v", Seq: 4, Lat: 41, Lng: -73, EventTime: t5.Add(time.Hour)},         // late, though its clock is ahead
		{VehicleID: "v", Seq: 1, Lat: 40.75, Lng: -73.96, Available: true, EventTime: t5}, // very late
	}
	for i, u := range stale {
		want := ErrOutOfOrderSeq
		if i < 2 {
			want = ErrDuplicateSeq
		}
		err := ix.Apply(u)
		if !errors.Is(err, want) || !errors.Is(err, ErrStaleSeq) {
			t.Errorf("Apply(%+v): got error %v, want %v", u, err, want)
		}
	}
	want := model{"v": {VehicleID: "v", Seq: 5, Lat: 40.75, Lng: -73.96, Available: true, EventTime: t5}}
	compareNearest(t, ix, want, 40.75, -73.96, 1)
	// A gap in the numbers is fine: lost updates are never waited for.
	newer := Update{VehicleID: "v", Seq: 900, Lat: 40.8, Lng: -73.9, Available: true}
	mustApply(t, ix, newer)
	compareNearest(t, ix, model{"v": newer}, 40.75, -73.96, 1)
	checkInvariants(t, ix)
}

// Updates that arrive late, twice, or out of order, while vehicles move between cells and
// change status, leave exactly the newest state of each vehicle.
func TestApplyMatchesModel(t *testing.T) {
	for _, resolution := range resolutions {
		t.Run(fmt.Sprint("resolution ", resolution), func(t *testing.T) {
			t.Parallel()
			p := places(resolution)[0]
			update := rapid.Custom(func(t *rapid.T) Update {
				unit := rapid.Float64Range(-1, 1)
				lat, lng := p.at(unit.Draw(t, "x"), unit.Draw(t, "y"))
				return Update{
					VehicleID: rapid.SampledFrom([]string{"a", "b", "c", "d"}).Draw(t, "vehicle"),
					Seq:       rapid.Int64Range(1, 12).Draw(t, "seq"),
					Lat:       lat,
					Lng:       lng,
					Available: rapid.Bool().Draw(t, "available"),
				}
			})
			rapid.Check(t, func(t *rapid.T) {
				ix, m := newIndex(t, resolution), model{}
				for _, u := range rapid.SliceOfN(update, 0, 60).Draw(t, "updates") {
					if got, want := ix.Apply(u), m.apply(u); !errors.Is(got, want) {
						t.Fatalf("Apply(%+v): got error %v, want %v", u, got, want)
					}
					checkInvariants(t, ix)
				}
				compareNearest(t, ix, m, p.lat, p.lng, 10)
			})
		})
	}
}

// Updates and queries run at the same time. Under the race detector this catches missing
// locking; afterwards the index must hold each vehicle's newest update.
func TestConcurrentUpdatesAndQueries(t *testing.T) {
	const (
		vehicles = 200
		seqs     = 60
		writers  = 4
		readers  = 4
	)
	ix := newIndex(t, 9)
	p := places(9)[0]
	position := func(vehicle, seq int) Update {
		x := math.Mod(float64(vehicle)*0.37+float64(seq)*0.011, 2) - 1
		y := math.Mod(float64(vehicle)*0.73+float64(seq)*0.017, 2) - 1
		lat, lng := p.at(x, y)
		return Update{VehicleID: fmt.Sprintf("v%03d", vehicle), Seq: int64(seq), Lat: lat, Lng: lng, Available: (vehicle+seq)%7 != 0}
	}
	var writing, reading sync.WaitGroup
	done := make(chan struct{})
	for w := range writers {
		writing.Go(func() {
			// Every writer sends every update, each starting somewhere else, so each
			// update arrives several times and out of order.
			for i := range vehicles * seqs {
				n := (i + w*vehicles*seqs/writers) % (vehicles * seqs)
				if err := ix.Apply(position(n%vehicles, n/vehicles+1)); err != nil && !errors.Is(err, ErrStaleSeq) {
					t.Errorf("Apply: %v", err)
					return
				}
			}
		})
	}
	queries := make([]int, readers)
	for r := range readers {
		reading.Go(func() {
			for {
				got, err := ix.Nearest(p.lat, p.lng, 10)
				if err != nil {
					t.Errorf("Nearest: %v", err)
					return
				}
				seen := map[string]bool{}
				for i, n := range got {
					if seen[n.VehicleID] || (i > 0 && n.closer(got[i-1])) {
						t.Errorf("duplicate or unsorted result: %+v", got)
						return
					}
					seen[n.VehicleID] = true
				}
				queries[r]++
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	writing.Wait()
	close(done)
	reading.Wait()
	for r, n := range queries {
		if n == 0 {
			t.Errorf("reader %d ran no query", r)
		}
	}
	want := model{}
	for v := range vehicles {
		u := position(v, seqs)
		want[u.VehicleID] = u
	}
	compareNearest(t, ix, want, p.lat, p.lng, vehicles)
	checkInvariants(t, ix)
}

// FuzzApply sends two arbitrary updates for the same vehicle. Whatever the values, the
// index must not crash, must reject exactly the invalid and the stale ones, and must then
// still agree with the model.
func FuzzApply(f *testing.F) {
	f.Add("v", int64(1), 40.75, -73.96, true, int64(2), 40.76, -73.95, true)
	f.Add("v", int64(2), 40.75, -73.96, true, int64(1), 40.76, -73.95, false)
	f.Add("", int64(0), math.NaN(), math.Inf(1), false, int64(-1), 91.0, -181.0, true)
	f.Add("\xff", int64(math.MaxInt64), 90.0, 180.0, true, int64(math.MinInt64), -90.0, -180.0, true)
	f.Fuzz(func(t *testing.T, id string, seq1 int64, lat1, lng1 float64, available1 bool, seq2 int64, lat2, lng2 float64, available2 bool) {
		ix, m := newIndex(t, 9), model{}
		for _, u := range []Update{
			{VehicleID: id, Seq: seq1, Lat: lat1, Lng: lng1, Available: available1},
			{VehicleID: id, Seq: seq2, Lat: lat2, Lng: lng2, Available: available2},
		} {
			valid := id != "" && len([]rune(id)) <= 100 && u.Seq >= 1 &&
				u.Lat >= -90 && u.Lat <= 90 && u.Lng >= -180 && u.Lng <= 180
			err := ix.Apply(u)
			if !valid {
				if !isOneOf(err, ErrInvalidVehicleID, ErrInvalidSeq, ErrInvalidPosition) {
					t.Fatalf("Apply(%+v) is invalid, got error %v", u, err)
				}
				continue
			}
			if want := m.apply(u); !errors.Is(err, want) {
				t.Fatalf("Apply(%+v): got error %v, want %v", u, err, want)
			}
		}
		if ix.Len() != len(m) {
			t.Fatalf("index has %d vehicles, want %d", ix.Len(), len(m))
		}
		checkInvariants(t, ix)
		compareNearest(t, ix, m, 40.75, -73.96, 2)
	})
}
