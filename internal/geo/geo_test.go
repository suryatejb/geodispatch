package geo

import (
	"math"
	"testing"

	"github.com/uber/h3-go/v4"
	"pgregory.net/rapid"
)

// The expected values are written out, not computed from EarthRadiusMeters, so that a wrong
// radius fails the test.
func TestDistanceMetersKnownValues(t *testing.T) {
	const half = 20_015_109.355541296 // half way round the Earth: pi times H3's mean radius
	tests := []struct {
		name                   string
		lat1, lng1, lat2, lng2 float64
		want                   float64
	}{
		{"same point", 40.75, -73.96, 40.75, -73.96, 0},
		{"one degree of latitude", 40, -74, 41, -74, half / 180},
		{"one degree of longitude at the equator", 0, 10, 0, 11, half / 180},
		{"across the date line", 0, 179.5, 0, -179.5, half / 180},
		{"pole to pole", 90, 0, -90, 0, half},
		{"opposite points", 0, 0, 0, 180, half},
		{"every longitude is the same point at a pole", 90, 0, 90, 120, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DistanceMeters(tt.lat1, tt.lng1, tt.lat2, tt.lng2)
			if math.Abs(got-tt.want) > 1e-3 {
				t.Errorf("got %f m, want %f m", got, tt.want)
			}
		})
	}
}

// The stop rule in the index relies on distances being symmetric and on no detour being
// shorter than the direct way.
func TestDistanceMetersIsAMetric(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		lat, lng := rapid.Float64Range(-90, 90), rapid.Float64Range(-180, 180)
		aLat, aLng := lat.Draw(t, "aLat"), lng.Draw(t, "aLng")
		bLat, bLng := lat.Draw(t, "bLat"), lng.Draw(t, "bLng")
		cLat, cLng := lat.Draw(t, "cLat"), lng.Draw(t, "cLng")
		ab := DistanceMeters(aLat, aLng, bLat, bLng)
		if ba := DistanceMeters(bLat, bLng, aLat, aLng); math.Abs(ab-ba) > 1e-6 {
			t.Fatalf("a to b is %f m but b to a is %f m", ab, ba)
		}
		ac := DistanceMeters(aLat, aLng, cLat, cLng)
		cb := DistanceMeters(cLat, cLng, bLat, bLng)
		// Rounding costs up to about 0.1 m when two points are nearly opposite.
		if ab > ac+cb+0.5 {
			t.Fatalf("direct %f m is longer than the detour %f m", ab, ac+cb)
		}
	})
}

// The index's cells come from H3, and its stop rule compares distances with the size of
// those cells, so distances must be H3's own.
func TestDistanceMetersMatchesH3(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		lat, lng := rapid.Float64Range(-90, 90), rapid.Float64Range(-180, 180)
		aLat, aLng := lat.Draw(t, "aLat"), lng.Draw(t, "aLng")
		bLat, bLng := lat.Draw(t, "bLat"), lng.Draw(t, "bLng")
		got := DistanceMeters(aLat, aLng, bLat, bLng)
		want := h3.GreatCircleDistanceM(h3.NewLatLng(aLat, aLng), h3.NewLatLng(bLat, bLng))
		if math.Abs(got-want) > 1e-6*want+1e-6 {
			t.Fatalf("got %f m, H3 says %f m", got, want)
		}
	})
}
