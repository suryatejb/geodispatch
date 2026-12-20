package index

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"testing"

	"github.com/uber/h3-go/v4"
	"pgregory.net/rapid"

	"github.com/suryatejb/geodispatch/internal/geo"
)

// fataler is what *testing.T, *testing.F and *rapid.T have in common.
type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func newIndex(t fataler, resolution int) *Index {
	t.Helper()
	ix, err := New(resolution)
	if err != nil {
		t.Fatalf("New(%d): %v", resolution, err)
	}
	return ix
}

func mustApply(t fataler, ix *Index, u Update) {
	t.Helper()
	if err := ix.Apply(u); err != nil {
		t.Fatalf("Apply(%+v): %v", u, err)
	}
}

// model is the simplest possible index: the newest update of each vehicle. The real one
// must always agree with it.
type model map[string]Update

func (m model) apply(u Update) error {
	if old, ok := m[u.VehicleID]; ok && u.Seq <= old.Seq {
		return ErrStaleSeq
	}
	m[u.VehicleID] = u
	return nil
}

// nearest measures the distance to every vehicle and sorts. It is slow and obviously right.
func (m model) nearest(lat, lng float64, k int) []Neighbor {
	var all []Neighbor
	for _, u := range m {
		if u.Available {
			all = append(all, Neighbor{
				VehicleID:      u.VehicleID,
				Lat:            u.Lat,
				Lng:            u.Lng,
				DistanceMeters: geo.DistanceMeters(lat, lng, u.Lat, u.Lng),
				Seq:            u.Seq,
				UpdatedAt:      u.EventTime,
			})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].DistanceMeters != all[j].DistanceMeters {
			return all[i].DistanceMeters < all[j].DistanceMeters
		}
		return all[i].VehicleID < all[j].VehicleID
	})
	return all[:min(k, len(all))]
}

// compareNearest fails the test unless the index gives exactly the brute-force answer.
func compareNearest(t fataler, ix *Index, m model, lat, lng float64, k int) {
	t.Helper()
	got, err := ix.Nearest(lat, lng, k)
	if err != nil {
		t.Fatalf("Nearest(%v, %v, %d): %v", lat, lng, k, err)
	}
	want := m.nearest(lat, lng, k)
	if len(got) != len(want) {
		t.Fatalf("Nearest(%v, %v, %d) returned %d vehicles, brute force %d", lat, lng, k, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Nearest(%v, %v, %d) at resolution %d, result %d of %d:\n  index       %s at %.3f m\n  brute force %s at %.3f m",
				lat, lng, k, ix.resolution, i+1, len(want),
				got[i].VehicleID, got[i].DistanceMeters, want[i].VehicleID, want[i].DistanceMeters)
		}
	}
}

// checkInvariants checks that the parts of the index agree with each other.
func checkInvariants(t fataler, ix *Index) {
	t.Helper()
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	inCells := 0
	for cell, b := range ix.cells {
		if len(b.vehicles) == 0 {
			t.Fatalf("cell %v is kept although it is empty", cell)
		}
		for id, e := range b.vehicles {
			if ix.vehicles[id] != e || e.cell != cell || !e.available {
				t.Fatalf("cell %v lists vehicle %s, which is not there: %+v", cell, id, *e)
			}
		}
		inCells += len(b.vehicles)
	}
	available := 0
	for _, e := range ix.vehicles {
		if e.available {
			available++
		}
	}
	if inCells != available || ix.available != available {
		t.Fatalf("%d vehicles are available, %d are in cells, and the count says %d", available, inCells, ix.available)
	}
}

// place is an area to put a fleet in.
type place struct {
	name             string
	lat, lng         float64 // center
	latSpan, lngSpan float64 // half the width, in degrees
}

// places are the areas the property tests cover: the real one, and those where maps are
// awkward. H3 has twelve cells with five sides at each resolution, where rings are shorter.
func places(resolution int) []place {
	pentagons, err := h3.Pentagons(resolution)
	if err != nil {
		panic(err)
	}
	p, err := pentagons[3].LatLng()
	if err != nil {
		panic(err)
	}
	return []place{
		{name: "New York", lat: 40.75, lng: -73.96, latSpan: 0.05, lngSpan: 0.06},
		{name: "pentagon", lat: p.Lat, lng: p.Lng, latSpan: 0.03, lngSpan: 0.03},
		{name: "date line", lat: -17, lng: 180, latSpan: 0.05, lngSpan: 0.05},
		{name: "north pole", lat: 89.97, lng: 0, latSpan: 0.03, lngSpan: 180},
		{name: "whole world", lat: 0, lng: 0, latSpan: 90, lngSpan: 180},
	}
}

// at returns the point x, y of the place, each from -1 to 1.
func (p place) at(x, y float64) (lat, lng float64) {
	lat = max(-90, min(90, p.lat+x*p.latSpan))
	lng = p.lng + y*p.lngSpan
	if lng > 180 {
		lng -= 360
	}
	return lat, lng
}

// drawFleet makes a fleet that is either spread evenly or crowded around a few hot spots
// whose popularity falls off like 1/rank (Zipf). A smaller size gives the first vehicles
// of the same fleet, so rapid can shrink a failure to few vehicles.
func drawFleet(t *rapid.T, p place, maxSize int) []Update {
	size := rapid.IntRange(0, maxSize).Draw(t, "fleet size")
	clustered := rapid.Bool().Draw(t, "clustered")
	rng := rand.New(rand.NewPCG(rapid.Uint64().Draw(t, "fleet seed"), 0))
	var spots [][2]float64
	var weights []float64
	total := 0.0
	for rank := 1; rank <= 12; rank++ {
		spots = append(spots, [2]float64{rng.Float64()*2 - 1, rng.Float64()*2 - 1})
		total += 1 / float64(rank)
		weights = append(weights, total)
	}
	fleet := make([]Update, size)
	for i := range fleet {
		x, y := rng.Float64()*2-1, rng.Float64()*2-1
		if clustered {
			spot := spots[sort.SearchFloat64s(weights, rng.Float64()*total)]
			x = max(-1, min(1, spot[0]+rng.NormFloat64()*0.03))
			y = max(-1, min(1, spot[1]+rng.NormFloat64()*0.03))
		}
		lat, lng := p.at(x, y)
		if i > 0 && rng.IntN(20) == 0 {
			lat, lng = fleet[i-1].Lat, fleet[i-1].Lng // the same spot, so distances tie
		}
		fleet[i] = Update{
			VehicleID: fmt.Sprintf("vehicle-%05d", rng.IntN(1_000_000)),
			Seq:       int64(i + 1),
			Lat:       lat,
			Lng:       lng,
			Available: rng.IntN(10) > 0,
		}
	}
	return fleet
}

// drawQuery picks a point to search from: anywhere in the place, on a corner or an edge of
// a cell, exactly on a vehicle, or far from the fleet.
func drawQuery(t *rapid.T, p place, resolution int, fleet []Update) (lat, lng float64) {
	unit := rapid.Float64Range(-1, 1)
	lat, lng = p.at(unit.Draw(t, "x"), unit.Draw(t, "y"))
	switch kind := rapid.SampledFrom([]string{"anywhere", "corner", "edge", "vehicle", "far"}).Draw(t, "query"); kind {
	case "corner", "edge":
		corners := cellCorners(t, lat, lng, resolution)
		i := rapid.IntRange(0, len(corners)-1).Draw(t, "corner")
		a, b := corners[i], corners[(i+1)%len(corners)]
		if kind == "corner" || math.Abs(a.Lng-b.Lng) > 180 {
			return a.Lat, a.Lng
		}
		return (a.Lat + b.Lat) / 2, (a.Lng + b.Lng) / 2
	case "vehicle":
		if len(fleet) > 0 {
			u := fleet[rapid.IntRange(0, len(fleet)-1).Draw(t, "vehicle")]
			return u.Lat, u.Lng
		}
	case "far":
		return -lat, rapid.Float64Range(-180, 180).Draw(t, "far lng")
	}
	return lat, lng
}

func cellCorners(t fataler, lat, lng float64, resolution int) h3.CellBoundary {
	t.Helper()
	cell, err := h3.LatLngToCell(h3.NewLatLng(lat, lng), resolution)
	if err != nil {
		t.Fatalf("cell of %v, %v: %v", lat, lng, err)
	}
	corners, err := cell.Boundary()
	if err != nil {
		t.Fatalf("boundary of %v: %v", cell, err)
	}
	return corners
}

func isOneOf(err error, allowed ...error) bool {
	for _, a := range allowed {
		if errors.Is(err, a) {
			return true
		}
	}
	return false
}

var _ fataler = (*testing.T)(nil)
