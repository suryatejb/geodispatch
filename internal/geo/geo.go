// Package geo holds the one distance function that everything in GeoDispatch uses. The
// index and the tests that check it share it, so they can never disagree about which
// vehicle is closer.
package geo

import "math"

// EarthRadiusMeters is the mean Earth radius, with the value H3 uses.
const EarthRadiusMeters = 6371007.180918475

// DistanceMeters returns the great-circle distance between two points given in degrees,
// on a spherical Earth (the haversine formula).
func DistanceMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const rad = math.Pi / 180
	sinLat := math.Sin((lat2 - lat1) * rad / 2)
	sinLng := math.Sin((lng2 - lng1) * rad / 2)
	h := sinLat*sinLat + math.Cos(lat1*rad)*math.Cos(lat2*rad)*sinLng*sinLng
	// Rounding can push h just above 1 for opposite points on the globe.
	return 2 * EarthRadiusMeters * math.Asin(math.Sqrt(math.Min(1, h)))
}
