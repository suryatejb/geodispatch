package index

import (
	"container/heap"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/uber/h3-go/v4"

	"github.com/suryatejb/geodispatch/internal/geo"
)

// Neighbor is one result of a nearest-k search.
type Neighbor struct {
	VehicleID      string
	Lat, Lng       float64
	DistanceMeters float64
	Seq            int64
	EventTime      time.Time // event time of the update the position came from
}

// closer orders results by distance, then by vehicle ID, so that the same fleet always
// gives the same answer.
func (n Neighbor) closer(m Neighbor) bool {
	if n.DistanceMeters != m.DistanceMeters {
		return n.DistanceMeters < m.DistanceMeters
	}
	return n.VehicleID < m.VehicleID
}

// cellReachMeters returns a distance that no point of a cell exceeds, measured from the
// cell's center, for any cell of the given resolution anywhere on Earth.
//
// H3 draws its hexagons on the flat faces of an icosahedron around the Earth. On a face,
// the centers of neighboring cells are a fixed distance apart: h3UnitLength, divided by
// the square root of 7 for each resolution step. The corners of a regular hexagon are that
// spacing divided by the square root of 3 from its center, and no point is further away.
// Projecting a face onto the sphere (the gnomonic projection) only ever shortens
// distances, so the flat value, times the Earth's radius, is an upper limit on the sphere.
//
// The extra 1% (0.8 m or more) is a safety margin for floating-point rounding in the
// projection and in the distance function, which is far smaller.
func cellReachMeters(resolution int) float64 {
	const (
		h3UnitLength = 0.38196601125010500003 // RES0_U_GNOMONIC in the H3 source
		safetyMargin = 1.01
	)
	spacing := h3UnitLength / math.Pow(math.Sqrt(7), float64(resolution))
	return spacing / math.Sqrt(3) * geo.EarthRadiusMeters * safetyMargin
}

// Nearest returns the k available vehicles closest to a point, nearest first, or all of
// them if there are fewer than k.
//
// It searches the cell containing the point, then the ring of cells around it, then the
// next ring, and so on. Having found k vehicles is not enough to stop: the point can be
// near the edge of its cell, with a closer vehicle just across it. The search stops only
// when no unsearched cell can hold a closer vehicle, which it knows from this bound:
//
//   - Anything outside the rings searched so far lies in ring n (the next one) or beyond.
//     Neighboring cells are at most one ring apart, so the shortest path to it enters some
//     cell c of ring n, at a point x.
//   - The path is at least as long as the distance to x. By the triangle inequality, that
//     is at least the distance to the center of c, minus the distance from that center to
//     x, which is at most cellReachMeters.
//   - So nothing unsearched is closer than the smallest value, over all cells c in ring n,
//     of (distance to the center of c) - cellReachMeters.
func (ix *Index) Nearest(lat, lng float64, k int) ([]Neighbor, error) {
	if !validPosition(lat, lng) {
		return nil, ErrInvalidPosition
	}
	if k < 1 {
		return nil, ErrInvalidK
	}
	origin, err := h3.LatLngToCell(h3.NewLatLng(lat, lng), ix.resolution)
	if err != nil {
		return nil, fmt.Errorf("finding the cell: %w", err)
	}

	ix.mu.RLock()
	defer ix.mu.RUnlock()
	s := search{lat: lat, lng: lng, k: min(k, ix.available), reach: ix.reach}
	if s.k == 0 {
		return nil, nil
	}
	for n := 0; s.seen < ix.available; n++ {
		// Once the rings would cover more cells than are occupied, looking at every
		// occupied cell is cheaper. This also bounds a search far away from the fleet,
		// which would otherwise walk through millions of empty cells.
		if diskSize(n) > len(ix.cells) {
			s.reset()
			for _, b := range ix.cells {
				s.visit(b, s.bound(b.centerLat, b.centerLng))
			}
			break
		}
		ring, err := origin.GridRing(n)
		if err != nil {
			return nil, fmt.Errorf("finding ring %d: %w", n, err)
		}
		bounds := make([]float64, len(ring))
		nearest := math.Inf(1)
		for i, c := range ring {
			center, err := c.LatLng()
			if err != nil {
				return nil, fmt.Errorf("finding the cell center: %w", err)
			}
			bounds[i] = s.bound(center.Lat, center.Lng)
			nearest = min(nearest, bounds[i])
		}
		if s.ruledOut(nearest) {
			break
		}
		for i, c := range ring {
			if b := ix.cells[c]; b != nil {
				s.visit(b, bounds[i])
			}
		}
	}
	sort.Slice(s.best, func(i, j int) bool { return s.best[i].closer(s.best[j]) })
	return s.best, nil
}

// diskSize returns how many cells rings 0 to n hold together (slightly fewer around one of
// H3's twelve pentagons).
func diskSize(n int) int { return 1 + 3*n*(n+1) }

// search collects the best k vehicles seen so far.
type search struct {
	lat, lng float64
	k        int
	reach    float64
	seen     int       // available vehicles looked at or ruled out
	best     worstHeap // at most k
}

func (s *search) reset() { s.seen, s.best = 0, s.best[:0] }

// bound returns a distance that no point in the cell with this center is closer than.
func (s *search) bound(centerLat, centerLng float64) float64 {
	return geo.DistanceMeters(s.lat, s.lng, centerLat, centerLng) - s.reach
}

// ruledOut reports whether a vehicle at this distance or further cannot be a result. At
// exactly the distance of the worst result it still can, through its vehicle ID.
func (s *search) ruledOut(distance float64) bool {
	return len(s.best) == s.k && distance > s.best[0].DistanceMeters
}

func (s *search) visit(b *bucket, bound float64) {
	s.seen += len(b.vehicles)
	if s.ruledOut(bound) {
		return
	}
	for _, e := range b.vehicles {
		n := Neighbor{
			VehicleID:      e.vehicleID,
			Lat:            e.lat,
			Lng:            e.lng,
			DistanceMeters: geo.DistanceMeters(s.lat, s.lng, e.lat, e.lng),
			Seq:            e.seq,
			EventTime:      e.eventTime,
		}
		if len(s.best) < s.k {
			heap.Push(&s.best, n)
		} else if n.closer(s.best[0]) {
			s.best[0] = n
			heap.Fix(&s.best, 0)
		}
	}
}

// worstHeap keeps the worst result at the front, where it is quick to replace.
type worstHeap []Neighbor

func (h worstHeap) Len() int           { return len(h) }
func (h worstHeap) Less(i, j int) bool { return h[j].closer(h[i]) }
func (h worstHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }

// Push is part of heap.Interface.
func (h *worstHeap) Push(x any) { *h = append(*h, x.(Neighbor)) }

// Pop is part of heap.Interface. The search never removes a result, only replaces one.
func (h *worstHeap) Pop() any {
	last := len(*h) - 1
	n := (*h)[last]
	*h = (*h)[:last]
	return n
}
