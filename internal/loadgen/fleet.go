package loadgen

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/suryatejb/geodispatch/internal/geo"
)

// Box is a latitude and longitude range.
type Box struct {
	MinLat, MaxLat, MinLng, MaxLng float64
}

// GeoPulseBox is where GeoPulse's simulator puts vehicles: 112.40 km² of New York.
var GeoPulseBox = Box{MinLat: 40.700, MaxLat: 40.800, MinLng: -74.020, MaxLng: -73.900}

// Contains reports whether a point is inside the box, edges included.
func (b Box) Contains(lat, lng float64) bool {
	return lat >= b.MinLat && lat <= b.MaxLat && lng >= b.MinLng && lng <= b.MaxLng
}

// HotSpots places points either evenly in the box or near one of a few hot spots, whose
// popularity falls with rank as 1/rank^Exponent (Zipf).
type HotSpots struct {
	box      Box
	spots    [][2]float64 // lat, lng
	cum      []float64    // cumulative weights
	fraction float64      // share of points near a spot; the rest are spread evenly
	spread   float64      // standard deviation around a spot, in meters
}

// HotSpotConfig sets up HotSpots.
type HotSpotConfig struct {
	Count    int     // number of hot spots
	Exponent float64 // Zipf exponent, above 0
	Fraction float64 // 0 to 1
	SpreadM  float64 // meters
}

// NewHotSpots places the spots with rng, evenly over the box.
func NewHotSpots(box Box, c HotSpotConfig, rng *rand.Rand) (*HotSpots, error) {
	if c.Fraction < 0 || c.Fraction > 1 || (c.Fraction > 0 && (c.Count < 1 || c.Exponent <= 0 || c.SpreadM <= 0)) {
		return nil, fmt.Errorf("invalid hot spots: %+v", c)
	}
	h := &HotSpots{box: box, fraction: c.Fraction, spread: c.SpreadM}
	total := 0.0
	for rank := 1; rank <= c.Count; rank++ {
		h.spots = append(h.spots, [2]float64{uniform(rng, box.MinLat, box.MaxLat), uniform(rng, box.MinLng, box.MaxLng)})
		total += 1 / math.Pow(float64(rank), c.Exponent)
		h.cum = append(h.cum, total)
	}
	return h, nil
}

// SpotIndex draws a hot spot by its Zipf weight.
func (h *HotSpots) SpotIndex(rng *rand.Rand) int {
	return sort.SearchFloat64s(h.cum, rng.Float64()*h.cum[len(h.cum)-1])
}

// Point draws a position inside the box.
func (h *HotSpots) Point(rng *rand.Rand) (lat, lng float64) {
	if len(h.spots) == 0 || rng.Float64() >= h.fraction {
		return uniform(rng, h.box.MinLat, h.box.MaxLat), uniform(rng, h.box.MinLng, h.box.MaxLng)
	}
	s := h.spots[h.SpotIndex(rng)]
	dLat, dLng := metersToDegrees(s[0])
	lat = clamp(s[0]+rng.NormFloat64()*h.spread*dLat, h.box.MinLat, h.box.MaxLat)
	lng = clamp(s[1]+rng.NormFloat64()*h.spread*dLng, h.box.MinLng, h.box.MaxLng)
	return lat, lng
}

// Vehicle is one simulated vehicle.
type Vehicle struct {
	ID       string
	Seq      int64
	Lat, Lng float64
	Heading  float64 // radians, 0 = north
	SpeedKmh float64
	Moved    time.Time
}

// Fleet moves vehicles around the box at bounded speed. It is not safe for concurrent use.
type Fleet struct {
	box         Box
	maxSpeedKmh float64
	rng         *rand.Rand
	Vehicles    []Vehicle
	next        int
}

// NewFleet places n vehicles with spots and gives each a random heading and speed.
func NewFleet(n int, box Box, spots *HotSpots, maxSpeedKmh float64, rng *rand.Rand, now time.Time) *Fleet {
	f := &Fleet{box: box, maxSpeedKmh: maxSpeedKmh, rng: rng, Vehicles: make([]Vehicle, n)}
	for i := range f.Vehicles {
		lat, lng := spots.Point(rng)
		f.Vehicles[i] = Vehicle{
			ID:       fmt.Sprintf("vehicle-%05d", i+1),
			Lat:      lat,
			Lng:      lng,
			Heading:  rng.Float64() * 2 * math.Pi,
			SpeedKmh: rng.Float64() * maxSpeedKmh,
			Moved:    now,
		}
	}
	return f
}

// NextUpdates moves the next n vehicles, in turn, to where they are at time now, and
// returns them with the next sequence number. Reaching an edge of the box, a vehicle
// turns back, so it never leaves.
func (f *Fleet) NextUpdates(n int, now time.Time) []Vehicle {
	out := make([]Vehicle, 0, n)
	for range n {
		v := &f.Vehicles[f.next]
		f.next = (f.next + 1) % len(f.Vehicles)
		f.move(v, now)
		v.Seq++
		out = append(out, *v)
	}
	return out
}

func (f *Fleet) move(v *Vehicle, now time.Time) {
	dt := now.Sub(v.Moved).Seconds()
	v.Moved = now
	if dt <= 0 {
		return
	}
	// Small random changes of heading and speed, so paths aren't straight lines.
	v.Heading += f.rng.NormFloat64() * 0.3
	v.SpeedKmh = clamp(v.SpeedKmh+f.rng.NormFloat64()*5, 0, f.maxSpeedKmh)
	meters := v.SpeedKmh / 3.6 * dt
	dLat, dLng := metersToDegrees(v.Lat)
	lat := v.Lat + math.Cos(v.Heading)*meters*dLat
	lng := v.Lng + math.Sin(v.Heading)*meters*dLng
	if lat < f.box.MinLat || lat > f.box.MaxLat {
		v.Heading = math.Pi - v.Heading
		lat = reflect(lat, f.box.MinLat, f.box.MaxLat)
	}
	if lng < f.box.MinLng || lng > f.box.MaxLng {
		v.Heading = -v.Heading
		lng = reflect(lng, f.box.MinLng, f.box.MaxLng)
	}
	v.Lat, v.Lng = lat, lng
}

// metersToDegrees returns how many degrees of latitude and of longitude one meter is,
// at the given latitude.
func metersToDegrees(lat float64) (dLat, dLng float64) {
	perDegree := geo.EarthRadiusMeters * math.Pi / 180
	return 1 / perDegree, 1 / (perDegree * math.Cos(lat*math.Pi/180))
}

// reflect mirrors a value that overshot a range back into it. A single step is far
// shorter than the box, so one reflection is enough; clamp covers the rest.
func reflect(x, lo, hi float64) float64 {
	if x < lo {
		x = 2*lo - x
	}
	if x > hi {
		x = 2*hi - x
	}
	return clamp(x, lo, hi)
}

func clamp(x, lo, hi float64) float64 { return max(lo, min(hi, x)) }

func uniform(rng *rand.Rand, lo, hi float64) float64 { return lo + rng.Float64()*(hi-lo) }

// WithFraction returns the same hot spots with another share of points placed near them.
func WithFraction(h HotSpots, fraction float64) HotSpots {
	h.fraction = clamp(fraction, 0, 1)
	return h
}
