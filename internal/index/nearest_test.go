package index

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/uber/h3-go/v4"
	"pgregory.net/rapid"

	"github.com/suryatejb/geodispatch/internal/geo"
)

var resolutions = []int{8, 9, 10}

// The main test of the search: on any fleet and from any point, the index gives exactly
// the answer that measuring the distance to every vehicle gives.
func TestNearestMatchesBruteForce(t *testing.T) {
	for _, resolution := range resolutions {
		for _, p := range places(resolution) {
			t.Run(fmt.Sprintf("resolution %d/%s", resolution, p.name), func(t *testing.T) {
				t.Parallel()
				rapid.Check(t, func(t *rapid.T) {
					ix, m := newIndex(t, resolution), model{}
					fleet := drawFleet(t, p, 1500)
					for _, u := range fleet {
						m[u.VehicleID] = u // seq only grows within a fleet
						mustApply(t, ix, u)
					}
					for range 5 {
						lat, lng := drawQuery(t, p, resolution, fleet)
						k := rapid.OneOf(rapid.IntRange(1, 20), rapid.IntRange(1, 2000)).Draw(t, "k")
						compareNearest(t, ix, m, lat, lng, k)
					}
				})
			})
		}
	}
}

// The case that an early stop gets wrong, written out by hand: one vehicle in the
// rider's own cell, and a closer one just across the cell's edge.
func TestNearestLooksAcrossTheCellEdge(t *testing.T) {
	for _, resolution := range resolutions {
		t.Run(fmt.Sprint("resolution ", resolution), func(t *testing.T) {
			corners := cellCorners(t, 40.75, -73.96, resolution)
			cell, err := h3.LatLngToCell(h3.NewLatLng(40.75, -73.96), resolution)
			if err != nil {
				t.Fatal(err)
			}
			center, err := cell.LatLng()
			if err != nil {
				t.Fatal(err)
			}
			edgeLat, edgeLng := (corners[0].Lat+corners[1].Lat)/2, (corners[0].Lng+corners[1].Lng)/2
			// from moves along the line from the center (0) over the edge (1) and beyond.
			from := func(x float64) (lat, lng float64) {
				return center.Lat + x*(edgeLat-center.Lat), center.Lng + x*(edgeLng-center.Lng)
			}
			ix := newIndex(t, resolution)
			lat, lng := from(-0.5)
			mustApply(t, ix, Update{VehicleID: "same cell", Seq: 1, Lat: lat, Lng: lng, Available: true})
			lat, lng = from(1.1)
			mustApply(t, ix, Update{VehicleID: "across the edge", Seq: 1, Lat: lat, Lng: lng, Available: true})
			// Enough occupied cells elsewhere that the search goes ring by ring.
			for i := range 200 {
				mustApply(t, ix, Update{VehicleID: fmt.Sprint("filler ", i), Seq: 1, Lat: 41 + float64(i)/50, Lng: -73, Available: true})
			}
			lat, lng = from(0.9)
			got, err := ix.Nearest(lat, lng, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].VehicleID != "across the edge" {
				t.Errorf("got %+v, want the vehicle across the edge", got)
			}
		})
	}
}

func TestNearestBreaksTiesByVehicleID(t *testing.T) {
	ix := newIndex(t, 9)
	for _, id := range []string{"d", "b", "a", "c"} {
		mustApply(t, ix, Update{VehicleID: id, Seq: 1, Lat: 40.75, Lng: -73.96, Available: true})
	}
	got, err := ix.Nearest(40.751, -73.961, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].VehicleID != "a" || got[1].VehicleID != "b" || got[2].VehicleID != "c" {
		t.Errorf("got %+v, want a, b, c", got)
	}
}

func TestNearestOnSmallAndEmptyFleets(t *testing.T) {
	ix := newIndex(t, 9)
	nearest := func(k int) int {
		t.Helper()
		got, err := ix.Nearest(40.75, -73.96, k)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if n := nearest(5); n != 0 {
		t.Errorf("empty index returned %d vehicles", n)
	}
	mustApply(t, ix, Update{VehicleID: "offline", Seq: 1, Lat: 40.75, Lng: -73.96})
	if n := nearest(5); n != 0 {
		t.Errorf("index with only an unavailable vehicle returned %d", n)
	}
	// On the other side of the world: found without walking every ring in between.
	mustApply(t, ix, Update{VehicleID: "far", Seq: 1, Lat: -40.75, Lng: 106, Available: true})
	mustApply(t, ix, Update{VehicleID: "near", Seq: 1, Lat: 40.75, Lng: -73.96, Available: true})
	if n := nearest(math.MaxInt); n != 2 {
		t.Errorf("k larger than the fleet returned %d vehicles, want 2", n)
	}
}

func TestNearestRejectsBadQueries(t *testing.T) {
	ix := newIndex(t, 9)
	tests := []struct {
		lat, lng float64
		k        int
		want     error
	}{
		{91, 0, 1, ErrInvalidPosition},
		{0, -181, 1, ErrInvalidPosition},
		{math.NaN(), 0, 1, ErrInvalidPosition},
		{0, math.Inf(1), 1, ErrInvalidPosition},
		{0, 0, 0, ErrInvalidK},
		{0, 0, -1, ErrInvalidK},
	}
	for _, tt := range tests {
		if _, err := ix.Nearest(tt.lat, tt.lng, tt.k); !errors.Is(err, tt.want) {
			t.Errorf("Nearest(%v, %v, %d): got error %v, want %v", tt.lat, tt.lng, tt.k, err, tt.want)
		}
	}
}

// cellReachMeters is derived on paper. This checks it against H3 itself: no corner of any
// sampled cell is further from the center than the reach without its safety margin. The
// sample covers the whole world, the pentagons, and the cells around them.
func TestCellReachCoversEveryCell(t *testing.T) {
	for _, resolution := range resolutions {
		t.Run(fmt.Sprint("resolution ", resolution), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(1, uint64(resolution)))
			cells, err := h3.Pentagons(resolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range cells[:12] {
				around, err := p.GridDisk(3)
				if err != nil {
					t.Fatal(err)
				}
				cells = append(cells, around...)
			}
			for range 20_000 {
				// asin gives points spread evenly over the sphere.
				lat := math.Asin(rng.Float64()*2-1) * 180 / math.Pi
				c, err := h3.LatLngToCell(h3.NewLatLng(lat, rng.Float64()*360-180), resolution)
				if err != nil {
					t.Fatal(err)
				}
				cells = append(cells, c)
			}
			limit, longest := cellReachMeters(resolution)/1.01, 0.0
			for _, c := range cells {
				center, err := c.LatLng()
				if err != nil {
					t.Fatal(err)
				}
				corners, err := c.Boundary()
				if err != nil {
					t.Fatal(err)
				}
				for _, corner := range corners {
					longest = max(longest, geo.DistanceMeters(center.Lat, center.Lng, corner.Lat, corner.Lng))
				}
			}
			t.Logf("longest center-to-corner distance in %d cells: %.3f m; derived limit: %.3f m", len(cells), longest, limit)
			if longest > limit {
				t.Errorf("a cell reaches %.6f m, beyond the derived limit of %.6f m", longest, limit)
			}
			if longest < 0.9*limit {
				t.Errorf("the limit of %.3f m is far above anything seen (%.3f m), so the derivation is suspect", limit, longest)
			}
		})
	}
}
